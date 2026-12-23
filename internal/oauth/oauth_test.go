package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mikelorant/imprint/internal/tokenstore"
)

func newTestStore(t *testing.T, name string) *tokenstore.Store {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod temp dir: %v", err)
	}
	store, err := tokenstore.NewAt(dir, name)
	if err != nil {
		t.Fatalf("tokenstore.NewAt: %v", err)
	}
	return store
}

func TestAuthorizeSetsBearerAndRotatesRefreshToken(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Form.Get("action") != "requesttoken" {
			t.Errorf("action = %q, want requesttoken", r.Form.Get("action"))
		}
		if r.Form.Get("grant_type") != "refresh_token" {
			t.Errorf("grant_type = %q, want refresh_token", r.Form.Get("grant_type"))
		}
		if r.Form.Get("refresh_token") != "refresh-old" {
			t.Errorf("refresh_token = %q, want refresh-old", r.Form.Get("refresh_token"))
		}
		if r.Form.Get("client_id") != "cid-1" || r.Form.Get("client_secret") != "csec-1" {
			t.Errorf("missing client credentials in body")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 0,
			"body": map[string]any{
				"access_token":  "access-new",
				"refresh_token": "refresh-new",
			},
		})
	}))
	defer srv.Close()

	store := newTestStore(t, "withings")
	apiURL := "https://api.example.com/measure"
	tokenURL := srv.URL + "/v2/oauth2"
	now := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)

	if err := store.Save(context.Background(), tokenstore.Record{
		RefreshToken: "refresh-old",
		APIOrigin:    "https://api.example.com",
		TokenURL:     tokenURL,
		CreatedAt:    now,
		UpdatedAt:    now,
	}); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	client := &OAuth2{
		Config: Config{
			Name:         "withings",
			ClientID:     "cid-1",
			ClientSecret: "csec-1",
			AuthorizeURL: "https://auth.example.com/oauth2",
			TokenURL:     tokenURL,
			TokenParams:  map[string]string{"action": "requesttoken"},
			TokenRoot:    "body",
			StatusCheck:  StatusExpectation{Field: "status", Value: int64(0)},
			ClientAuth:   ClientAuthBody,
			PKCE:         false,
		},
		Store:     store,
		Transport: srv.Client().Transport,
		Now:       func() time.Time { return now.Add(time.Minute) },
	}

	// Verify Authorize matches source.HTTP's hook signature.
	var hook func(context.Context, *http.Request) error = client.Authorize
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, apiURL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if err := hook(context.Background(), req); err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer access-new" {
		t.Fatalf("Authorization = %q, want %q", got, "Bearer access-new")
	}
	if calls.Load() != 1 {
		t.Fatalf("token endpoint calls = %d, want 1", calls.Load())
	}

	saved, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if saved.RefreshToken != "refresh-new" {
		t.Fatalf("saved RefreshToken = %q, want refresh-new", saved.RefreshToken)
	}
}

func TestTokenBasicAuthEscapingAndNoRefreshRotation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok {
			t.Errorf("expected HTTP Basic auth header")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if user != url.QueryEscape("client id+1") || pass != url.QueryEscape("sec:ret/1") {
			t.Errorf("basic auth = (%q, %q), want RFC 6749 escaped values", user, pass)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "tok-basic",
		})
	}))
	defer srv.Close()

	store := newTestStore(t, "basic")
	tokenURL := srv.URL + "/token"
	if err := store.Save(context.Background(), tokenstore.Record{
		RefreshToken: "rt-keep",
		APIOrigin:    "https://api.example.com",
		TokenURL:     tokenURL,
	}); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	client := &OAuth2{
		Config: Config{
			Name:         "basic",
			ClientID:     "client id+1",
			ClientSecret: "sec:ret/1",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenURL,
			ClientAuth:   ClientAuthBasic,
			PKCE:         true,
		},
		Store: store,
	}

	tok, err := client.Token(context.Background(), "https://api.example.com/data")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if tok != "tok-basic" {
		t.Fatalf("Token = %q, want tok-basic", tok)
	}

	saved, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if saved.RefreshToken != "rt-keep" {
		t.Fatalf("saved RefreshToken = %q, want rt-keep", saved.RefreshToken)
	}
}

func TestBindingMismatchNeverContactsTokenEndpoint(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	store := newTestStore(t, "pinned")
	pinnedTokenURL := srv.URL + "/v2/oauth2"
	if err := store.Save(context.Background(), tokenstore.Record{
		RefreshToken: "rt-secret",
		APIOrigin:    "https://good.example.com",
		TokenURL:     pinnedTokenURL,
	}); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	tests := []struct {
		name      string
		targetURL string
		tokenURL  string
	}{
		{name: "different host", targetURL: "https://evil.example.com/api", tokenURL: pinnedTokenURL},
		{name: "different port", targetURL: "https://good.example.com:8443/api", tokenURL: pinnedTokenURL},
		{name: "different token url", targetURL: "https://good.example.com/api", tokenURL: srv.URL + "/other"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := &OAuth2{
				Config: Config{
					Name:         "pinned",
					ClientID:     "cid",
					ClientSecret: "csec",
					AuthorizeURL: "https://auth.example.com/authorize",
					TokenURL:     tc.tokenURL,
					PKCE:         true,
				},
				Store: store,
			}
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, tc.targetURL, nil)
			err := client.Authorize(context.Background(), req)
			if err == nil {
				t.Fatal("expected binding mismatch error")
			}
			if req.Header.Get("Authorization") != "" {
				t.Fatal("Authorization header must not be set on error")
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("token endpoint was contacted %d times, want 0", calls.Load())
	}
}

func TestSaveFailurePreventsReturningAccessToken(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 0500 does not block root")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "should-not-be-used",
			"refresh_token": "refresh-rotated",
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	store, err := tokenstore.NewAt(dir, "savefail")
	if err != nil {
		t.Fatalf("NewAt: %v", err)
	}
	tokenURL := srv.URL + "/token"
	if err := store.Save(context.Background(), tokenstore.Record{
		RefreshToken: "refresh-initial",
		APIOrigin:    "https://api.example.com",
		TokenURL:     tokenURL,
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Make state dir read-only so creating the temp file during atomic rename fails.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod 0500: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	client := &OAuth2{
		Config: Config{
			Name:         "savefail",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenURL,
			PKCE:         true,
		},
		Store: store,
	}

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.com/data", nil)
	err = client.Authorize(context.Background(), req)
	if err == nil {
		t.Fatal("expected save failure to abort Authorize")
	}
	if req.Header.Get("Authorization") != "" {
		t.Fatalf("Authorization header must not be set when save failed, got %q", req.Header.Get("Authorization"))
	}
}

func TestTokenRejectsRedirectStatusCheckAndRedactsSecrets(t *testing.T) {
	const (
		secretClient  = "super-secret-client-value"
		secretRefresh = "super-secret-refresh-value"
		secretAccess  = "super-secret-access-value"
	)

	tests := []struct {
		name        string
		handler     http.HandlerFunc
		statusCheck StatusExpectation
		wantSubstr  string
	}{
		{
			name: "redirect refused",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "https://attacker.example.com/steal", http.StatusFound)
			},
			wantSubstr: "redirected",
		},
		{
			name: "status check rejects string zero",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":       "0",
					"access_token": secretAccess,
				})
			},
			statusCheck: StatusExpectation{Field: "status", Value: int64(0)},
			wantSubstr:  "unexpected status",
		},
		{
			name: "status check rejects non-zero with secret echoed",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":       503,
					"access_token": secretAccess,
					"error":        "bad " + secretClient + " " + secretRefresh + " " + secretAccess,
				})
			},
			statusCheck: StatusExpectation{Field: "status", Value: int64(0)},
			wantSubstr:  "[redacted]",
		},
		{
			name: "http 200 oauth error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":             "invalid_grant",
					"error_description": "expired " + secretRefresh,
				})
			},
			wantSubstr: "invalid_grant",
		},
		{
			name: "http 500 redacts secrets",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("boom " + secretClient + " " + secretRefresh))
			},
			wantSubstr: "500",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			store := newTestStore(t, "redact")
			tokenURL := srv.URL + "/token"
			if err := store.Save(context.Background(), tokenstore.Record{
				RefreshToken: secretRefresh,
				APIOrigin:    "https://api.example.com",
				TokenURL:     tokenURL,
			}); err != nil {
				t.Fatalf("Save: %v", err)
			}

			client := &OAuth2{
				Config: Config{
					Name:         "redact",
					ClientID:     "cid-redact",
					ClientSecret: secretClient,
					AuthorizeURL: "https://auth.example.com/authorize",
					TokenURL:     tokenURL,
					StatusCheck:  tc.statusCheck,
					PKCE:         true,
				},
				Store: store,
			}

			_, err := client.Token(context.Background(), "https://api.example.com/data")
			if err == nil {
				t.Fatal("expected error")
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantSubstr) {
				t.Errorf("error %q does not contain %q", msg, tc.wantSubstr)
			}
			for _, secret := range []string{secretClient, secretRefresh, secretAccess} {
				if strings.Contains(msg, secret) {
					t.Errorf("error %q leaked secret %q", msg, secret)
				}
			}
		})
	}
}

func TestValidateConfigRejectsUnsafeCombinations(t *testing.T) {
	base := Config{
		Name:         "svc",
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthorizeURL: "https://auth.example.com/authorize",
		TokenURL:     "https://auth.example.com/token",
		PKCE:         true,
	}

	bad := []struct {
		name   string
		mutate func(*Config)
	}{
		{name: "no secret without PKCE", mutate: func(c *Config) { c.ClientSecret = ""; c.PKCE = false }},
		{name: "basic without secret", mutate: func(c *Config) { c.ClientSecret = ""; c.ClientAuth = ClientAuthBasic }},
		{name: "reserved authorize param", mutate: func(c *Config) { c.AuthorizeParams = map[string]string{"state": "x"} }},
		{name: "reserved token param", mutate: func(c *Config) { c.TokenParams = map[string]string{"grant_type": "x"} }},
		{name: "status field without value", mutate: func(c *Config) { c.StatusCheck = StatusExpectation{Field: "status"} }},
		{name: "status value without field", mutate: func(c *Config) { c.StatusCheck = StatusExpectation{Value: int64(0)} }},
		{name: "float status value", mutate: func(c *Config) { c.StatusCheck = StatusExpectation{Field: "status", Value: 0.0} }},
		{name: "bad token_root", mutate: func(c *Config) { c.TokenRoot = ".body" }},
		{name: "http token url", mutate: func(c *Config) { c.TokenURL = "http://auth.example.com/token" }},
	}

	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.mutate(&cfg)
			if _, err := New(cfg, nil); err == nil {
				t.Fatalf("expected New to reject %s", tc.name)
			}
		})
	}
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

type cancelAfterReadTransport struct {
	base   http.RoundTripper
	cancel context.CancelFunc
}

func (rt *cancelAfterReadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: rt.cancel}
	return resp, nil
}

func TestTokenSavesRotatedRefreshTokenWhenContextCancelledAfterExchange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access-after-cancel",
			"refresh_token": "refresh-rotated-after-cancel",
		})
	}))
	defer srv.Close()

	store := newTestStore(t, "cancel-rotate")
	tokenURL := srv.URL + "/token"
	if err := store.Save(context.Background(), tokenstore.Record{
		RefreshToken: "refresh-initial",
		APIOrigin:    "https://api.example.com",
		TokenURL:     tokenURL,
	}); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := &OAuth2{
		Config: Config{
			Name:         "cancel-rotate",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenURL,
			PKCE:         true,
		},
		Store:     store,
		Transport: &cancelAfterReadTransport{base: srv.Client().Transport, cancel: cancel},
	}

	tok, err := client.Token(ctx, "https://api.example.com/data")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("expected context to be cancelled after exchange")
	}
	if tok != "access-after-cancel" {
		t.Fatalf("Token = %q, want access-after-cancel", tok)
	}

	saved, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if saved.RefreshToken != "refresh-rotated-after-cancel" {
		t.Fatalf("saved RefreshToken = %q, want refresh-rotated-after-cancel", saved.RefreshToken)
	}
}

func TestTokenRedactsStatusValueAndEncodedSecrets(t *testing.T) {
	const (
		clientID     = "cid<id>&1/2"
		clientSecret = "sec<ret>&a/b\"c"
		refreshTok   = "ref<tok>&x/y\"z"
		accessTok    = "acc<tok>&m/n\"p"
	)
	basicCreds := base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(clientID) + ":" + url.QueryEscape(clientSecret)))

	mustJSONEscape := func(s string) string {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		return string(b[1 : len(b)-1])
	}
	slashEscape := func(s string) string {
		return strings.ReplaceAll(mustJSONEscape(s), "/", `\/`)
	}

	tests := []struct {
		name        string
		clientAuth  ClientAuthMethod
		statusCheck StatusExpectation
		handler     http.HandlerFunc
		wantSubstr  string
		forbid      []string
	}{
		{
			name:        "string status value echoes refresh and client secret",
			clientAuth:  ClientAuthBody,
			statusCheck: StatusExpectation{Field: "status", Value: "ok"},
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":       "bad " + refreshTok + " " + clientSecret + " " + accessTok,
					"access_token": accessTok,
				})
			},
			wantSubstr: "[redacted]",
			forbid:     []string{refreshTok, clientSecret, accessTok},
		},
		{
			name:       "http 500 JSON-escaped and slash-escaped echoes",
			clientAuth: ClientAuthBody,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprintf(w, `{"msg":"%s %s %s"}`, mustJSONEscape(clientSecret), slashEscape(refreshTok), url.QueryEscape(clientSecret))
			},
			wantSubstr: "[redacted]",
			forbid: []string{
				mustJSONEscape(clientSecret),
				slashEscape(refreshTok),
				url.QueryEscape(clientSecret),
				clientSecret,
				refreshTok,
			},
		},
		{
			name:        "http 200 error echoes JSON-escaped and URL-encoded returned tokens",
			clientAuth:  ClientAuthBody,
			statusCheck: StatusExpectation{Field: "status", Value: int64(0)},
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":        500,
					"access_token":  accessTok,
					"refresh_token": refreshTok,
					"error":         "fail " + mustJSONEscape(accessTok) + " " + url.PathEscape(refreshTok) + " " + slashEscape(accessTok),
				})
			},
			wantSubstr: "[redacted]",
			forbid: []string{
				accessTok,
				refreshTok,
				mustJSONEscape(accessTok),
				url.PathEscape(refreshTok),
				slashEscape(accessTok),
			},
		},
		{
			name:       "http 401 echoes bare basic auth credentials",
			clientAuth: ClientAuthBasic,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = fmt.Fprintf(w, "invalid credentials %s", basicCreds)
			},
			wantSubstr: "[redacted]",
			forbid:     []string{basicCreds, clientSecret},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			store := newTestStore(t, "redact-encoded")
			tokenURL := srv.URL + "/token"
			if err := store.Save(context.Background(), tokenstore.Record{
				RefreshToken: refreshTok,
				APIOrigin:    "https://api.example.com",
				TokenURL:     tokenURL,
			}); err != nil {
				t.Fatalf("store.Save: %v", err)
			}

			client := &OAuth2{
				Config: Config{
					Name:         "redact-encoded",
					ClientID:     clientID,
					ClientSecret: clientSecret,
					AuthorizeURL: "https://auth.example.com/authorize",
					TokenURL:     tokenURL,
					ClientAuth:   tc.clientAuth,
					StatusCheck:  tc.statusCheck,
					PKCE:         true,
				},
				Store: store,
			}

			_, err := client.Token(context.Background(), "https://api.example.com/data")
			if err == nil {
				t.Fatal("expected error")
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantSubstr) {
				t.Errorf("error %q does not contain %q", msg, tc.wantSubstr)
			}
			for _, secret := range tc.forbid {
				if strings.Contains(msg, secret) {
					t.Errorf("error %q leaked %q", msg, secret)
				}
			}
		})
	}
}

func TestConcurrentTokenRefreshPreservesRotatedTokens(t *testing.T) {
	var mu sync.Mutex
	current := "rt-0"
	gen := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		got := r.Form.Get("refresh_token")

		mu.Lock()
		if got != current {
			want := current
			mu.Unlock()
			t.Errorf("stale refresh_token = %q, want %q", got, want)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gen++
		next := fmt.Sprintf("rt-%d", gen)
		current = next
		access := fmt.Sprintf("at-%d", gen)
		mu.Unlock()

		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  access,
			"refresh_token": next,
		})
	}))
	defer srv.Close()

	store := newTestStore(t, "concurrent")
	tokenURL := srv.URL + "/token"
	if err := store.Save(context.Background(), tokenstore.Record{
		RefreshToken: "rt-0",
		APIOrigin:    "https://api.example.com",
		TokenURL:     tokenURL,
	}); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	client := &OAuth2{
		Config: Config{
			Name:         "concurrent",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenURL,
			PKCE:         true,
		},
		Store: store,
	}

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.com/data", nil)
			if err != nil {
				errs <- err
				return
			}
			if i%2 == 0 {
				errs <- client.Authorize(context.Background(), req)
				return
			}
			_, err = client.Token(context.Background(), "https://api.example.com/data")
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent refresh error: %v", err)
		}
	}

	saved, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	want := fmt.Sprintf("rt-%d", workers)
	if saved.RefreshToken != want {
		t.Fatalf("saved RefreshToken = %q, want %q", saved.RefreshToken, want)
	}
}
