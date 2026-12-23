package oauth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mikelorant/imprint/internal/tokenstore"
)

func TestMain(m *testing.M) {
	var mu sync.Mutex
	var unexpected []string
	prev := openURL
	openURL = func(_ context.Context, rawURL string) error {
		mu.Lock()
		unexpected = append(unexpected, rawURL)
		mu.Unlock()
		return errors.New("test attempted to invoke default browser opener")
	}
	code := m.Run()
	openURL = prev
	mu.Lock()
	calls := unexpected
	mu.Unlock()
	if len(calls) > 0 {
		for _, u := range calls {
			_, _ = fmt.Fprintf(os.Stderr, "FAIL: unexpected browser open attempt: %s\n", u)
		}
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestLoginLoopbackCallbackWithPKCEAndHardening(t *testing.T) {
	port := freeLoopbackPort(t)
	redirectURL := fmt.Sprintf("http://127.0.0.1:%d/callback", port)

	var gotVerifier string
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Form.Get("grant_type") != "authorization_code" {
			t.Errorf("grant_type = %q", r.Form.Get("grant_type"))
		}
		if r.Form.Get("code") != "auth-code-123" {
			t.Errorf("code = %q", r.Form.Get("code"))
		}
		if r.Form.Get("redirect_uri") != redirectURL {
			t.Errorf("redirect_uri = %q", r.Form.Get("redirect_uri"))
		}
		gotVerifier = r.Form.Get("code_verifier")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access-from-login",
			"refresh_token": "refresh-from-login",
		})
	}))
	defer tokenSrv.Close()

	store := newTestStore(t, "login")
	client := &OAuth2{
		Config: Config{
			Name:         "login",
			ClientID:     "cid-login",
			ClientSecret: "csec-login",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenSrv.URL + "/token",
			RedirectURL:  redirectURL,
			Scope:        "user.metrics",
			PKCE:         true,
		},
		Store: store,
	}

	var authURL string
	callbackDone := make(chan error, 1)
	var out bytes.Buffer
	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/measure",
		Timeout:   5 * time.Second,
		Output:    &out,
		OpenURL: func(ctx context.Context, rawURL string) error {
			authURL = rawURL
			go func() {
				callbackDone <- exerciseCallback(rawURL, redirectURL)
			}()
			// Returning an error proves browser-open failure is non-fatal.
			return errors.New("no browser")
		},
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if cbErr := <-callbackDone; cbErr != nil {
		t.Fatalf("callback sequence: %v", cbErr)
	}

	parsedAuth, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse authURL: %v", err)
	}
	challenge := parsedAuth.Query().Get("code_challenge")
	if parsedAuth.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("expected code_challenge_method=S256")
	}
	sum := sha256.Sum256([]byte(gotVerifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if challenge != wantChallenge {
		t.Fatalf("PKCE challenge mismatch: got %q, want %q", challenge, wantChallenge)
	}

	saved, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if saved.RefreshToken != "refresh-from-login" {
		t.Fatalf("RefreshToken = %q", saved.RefreshToken)
	}
	if saved.APIOrigin != "https://api.example.com" {
		t.Fatalf("APIOrigin = %q", saved.APIOrigin)
	}
	if strings.Contains(out.String(), "csec-login") {
		t.Fatal("output leaked client_secret")
	}
}

func exerciseCallback(authURL, redirectURL string) error {
	parsed, err := url.Parse(authURL)
	if err != nil {
		return err
	}
	state := parsed.Query().Get("state")
	base, _ := url.Parse(redirectURL)
	hc := &http.Client{Timeout: 2 * time.Second}
	defer hc.CloseIdleConnections()

	// /favicon.ico returns 404 without aborting.
	favResp, err := hc.Get(fmt.Sprintf("http://%s/favicon.ico", base.Host))
	if err != nil {
		return err
	}
	_ = favResp.Body.Close()
	if favResp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("favicon status = %d, want 404", favResp.StatusCode)
	}

	// Bad state returns 400 without aborting or reflecting query params.
	badResp, err := hc.Get(redirectURL + "?state=wrong-state&code=bad-code")
	if err != nil {
		return err
	}
	badBody, _ := io.ReadAll(badResp.Body)
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		return fmt.Errorf("bad state status = %d, want 400", badResp.StatusCode)
	}
	if strings.Contains(string(badBody), "bad-code") || strings.Contains(string(badBody), "wrong-state") {
		return errors.New("bad state response reflected query parameters")
	}

	// Valid state returns 200 with strict security headers and no reflection.
	goodResp, err := hc.Get(redirectURL + "?state=" + url.QueryEscape(state) + "&code=auth-code-123")
	if err != nil {
		return err
	}
	goodBody, _ := io.ReadAll(goodResp.Body)
	_ = goodResp.Body.Close()
	if goodResp.StatusCode != http.StatusOK {
		return fmt.Errorf("good callback status = %d, want 200", goodResp.StatusCode)
	}
	if goodResp.Header.Get("Cache-Control") != "no-store" ||
		goodResp.Header.Get("Referrer-Policy") != "no-referrer" ||
		goodResp.Header.Get("Content-Security-Policy") != "default-src 'none'" ||
		goodResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		return errors.New("missing callback security headers")
	}
	if strings.Contains(string(goodBody), "auth-code-123") || strings.Contains(string(goodBody), state) {
		return errors.New("callback response reflected code or state")
	}
	return nil
}

func TestLoginManualPasteURLAndStateCheck(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Form.Get("code") != "manual-code-ok" {
			t.Errorf("code = %q, want manual-code-ok", r.Form.Get("code"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "acc-manual",
			"refresh_token": "ref-manual",
		})
	}))
	defer tokenSrv.Close()

	store := newTestStore(t, "manual")
	client := &OAuth2{
		Config: Config{
			Name:         "manual",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenSrv.URL + "/token",
			RedirectURL:  "https://redirect.example.com/callback", // non-loopback skips listener
			PKCE:         true,
		},
		Store: store,
	}

	// Mismatched state in pasted callback URL is rejected.
	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/data",
		NoBrowser: true,
		Timeout:   2 * time.Second,
		Input:     strings.NewReader("https://redirect.example.com/callback?state=bad&code=manual-code-ok\n"),
	})
	if err == nil || !strings.Contains(err.Error(), "invalid state") {
		t.Fatalf("expected invalid state error, got %v", err)
	}

	// Bare authorization code succeeds.
	err = client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/data",
		Manual:    true,
		Timeout:   2 * time.Second,
		Input:     strings.NewReader("manual-code-ok\n"),
	})
	if err != nil {
		t.Fatalf("manual bare code Login: %v", err)
	}

	saved, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if saved.RefreshToken != "ref-manual" {
		t.Fatalf("RefreshToken = %q, want ref-manual", saved.RefreshToken)
	}
}

func TestLoginTimeout(t *testing.T) {
	store := newTestStore(t, "timeout")
	client := &OAuth2{
		Config: Config{
			Name:         "timeout",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     "https://auth.example.com/token",
			RedirectURL:  "https://redirect.example.com/callback",
			PKCE:         true,
		},
		Store: store,
	}

	pr, pw := io.Pipe()
	defer func() { _ = pw.Close(); _ = pr.Close() }()

	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/data",
		Manual:    true,
		Timeout:   30 * time.Millisecond,
		Input:     pr,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestLoginSavesRefreshTokenWhenContextCancelledAfterExchange(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "acc-cancel",
			"refresh_token": "ref-saved-after-cancel",
		})
	}))
	defer tokenSrv.Close()

	store := newTestStore(t, "login-cancel")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := &OAuth2{
		Config: Config{
			Name:         "login-cancel",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenSrv.URL + "/token",
			RedirectURL:  "https://redirect.example.com/callback",
			PKCE:         true,
		},
		Store:     store,
		Transport: &cancelAfterReadTransport{base: tokenSrv.Client().Transport, cancel: cancel},
	}

	err := client.Login(ctx, LoginOptions{
		TargetURL: "https://api.example.com/data",
		Manual:    true,
		Timeout:   5 * time.Second,
		Input:     strings.NewReader("code-ok\n"),
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("expected context to be cancelled after token exchange")
	}

	saved, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if saved.RefreshToken != "ref-saved-after-cancel" {
		t.Fatalf("saved RefreshToken = %q, want ref-saved-after-cancel", saved.RefreshToken)
	}
}

func TestLoginCallbackAccessDeniedRedactsSecrets(t *testing.T) {
	port := freeLoopbackPort(t)
	redirectURL := fmt.Sprintf("http://127.0.0.1:%d/callback", port)

	store := newTestStore(t, "login-denied")
	client := &OAuth2{
		Config: Config{
			Name:         "login-denied",
			ClientID:     "cid-denied",
			ClientSecret: "csec-denied-secret",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     "https://auth.example.com/token",
			RedirectURL:  redirectURL,
			PKCE:         true,
		},
		Store: store,
	}

	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/measure",
		Timeout:   5 * time.Second,
		OpenURL: func(ctx context.Context, rawURL string) error {
			parsed, err := url.Parse(rawURL)
			if err != nil {
				return err
			}
			state := parsed.Query().Get("state")
			go func() {
				hc := &http.Client{Timeout: 2 * time.Second}
				defer hc.CloseIdleConnections()
				cbURL := redirectURL + "?state=" + url.QueryEscape(state) +
					"&error=access_denied&error_description=" + url.QueryEscape("denied csec-denied-secret")
				if resp, err := hc.Get(cbURL); err == nil {
					_ = resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err == nil {
		t.Fatal("expected access_denied error")
	}
	if !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("error %q missing access_denied", err.Error())
	}
	if strings.Contains(err.Error(), "csec-denied-secret") {
		t.Fatalf("error %q leaked client_secret", err.Error())
	}
	if _, loadErr := store.Load(context.Background()); !errors.Is(loadErr, tokenstore.ErrNotFound) {
		t.Fatalf("expected no saved record, got %v", loadErr)
	}
}

func TestLoginStatusCheckFailureDoesNotSaveRecord(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 503,
			"body": map[string]any{
				"access_token":  "acc-bad-status",
				"refresh_token": "ref-bad-status",
			},
			"error": "service unavailable ref-bad-status",
		})
	}))
	defer tokenSrv.Close()

	store := newTestStore(t, "login-status")
	client := &OAuth2{
		Config: Config{
			Name:         "login-status",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenSrv.URL + "/token",
			RedirectURL:  "https://redirect.example.com/callback",
			TokenRoot:    "body",
			StatusCheck:  StatusExpectation{Field: "status", Value: int64(0)},
			PKCE:         false,
		},
		Store: store,
	}

	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/data",
		Manual:    true,
		Timeout:   5 * time.Second,
		Input:     strings.NewReader("code-status\n"),
	})
	if err == nil {
		t.Fatal("expected status check error")
	}
	if strings.Contains(err.Error(), "ref-bad-status") {
		t.Fatalf("error %q leaked refresh_token", err.Error())
	}
	if _, loadErr := store.Load(context.Background()); !errors.Is(loadErr, tokenstore.ErrNotFound) {
		t.Fatalf("expected no saved record after status failure, got %v", loadErr)
	}
}

func TestLoginWithoutPKCEOmitsChallengeAndPreservesScope(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Form.Get("code_verifier") != "" {
			t.Errorf("code_verifier must be empty when PKCE is false, got %q", r.Form.Get("code_verifier"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "acc-nopkce",
			"refresh_token": "ref-nopkce",
		})
	}))
	defer tokenSrv.Close()

	store := newTestStore(t, "login-nopkce")
	const wantScope = "user.info,user.metrics"
	client := &OAuth2{
		Config: Config{
			Name:         "login-nopkce",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenSrv.URL + "/token",
			RedirectURL:  "https://redirect.example.com/callback",
			Scope:        wantScope,
			PKCE:         false,
		},
		Store: store,
	}

	var out bytes.Buffer
	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/data",
		Manual:    true,
		Timeout:   5 * time.Second,
		Input:     strings.NewReader("code-nopkce\n"),
		Output:    &out,
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	var authURL string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "Authorize:") {
			authURL = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "Authorize:"))
		}
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse auth URL %q: %v", authURL, err)
	}
	q := parsed.Query()
	if q.Has("code_challenge") || q.Has("code_challenge_method") {
		t.Fatalf("PKCE query parameters must be omitted when PKCE is false: %q", parsed.RawQuery)
	}
	if gotScope := q.Get("scope"); gotScope != wantScope {
		t.Fatalf("scope = %q, want %q", gotScope, wantScope)
	}
}

func TestLoginManualRejectsOversizedPaste(t *testing.T) {
	store := newTestStore(t, "login-oversize")
	client := &OAuth2{
		Config: Config{
			Name:         "login-oversize",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     "https://auth.example.com/token",
			RedirectURL:  "https://redirect.example.com/callback",
			PKCE:         true,
		},
		Store: store,
	}

	oversized := strings.Repeat("a", maxPasteLine+10) + "\n"
	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/data",
		Manual:    true,
		Timeout:   2 * time.Second,
		Input:     strings.NewReader(oversized),
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds size limit") {
		t.Fatalf("expected size limit error, got %v", err)
	}
}

func TestLoginLoopbackBadPasteWarnsAndAcceptsCallback(t *testing.T) {
	port := freeLoopbackPort(t)
	redirectURL := fmt.Sprintf("http://127.0.0.1:%d/callback", port)

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "acc-loopback-ok",
			"refresh_token": "ref-loopback-ok",
		})
	}))
	defer tokenSrv.Close()

	store := newTestStore(t, "login-badpaste")
	client := &OAuth2{
		Config: Config{
			Name:         "login-badpaste",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenSrv.URL + "/token",
			RedirectURL:  redirectURL,
			PKCE:         true,
		},
		Store: store,
	}

	var mu sync.Mutex
	var out bytes.Buffer
	syncOut := &lockedWriter{mu: &mu, w: &out}

	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/data",
		Timeout:   5 * time.Second,
		Input:     strings.NewReader("https://redirect.example.com/callback?state=wrong&code=bad\n"),
		Output:    syncOut,
		OpenURL: func(ctx context.Context, rawURL string) error {
			parsed, err := url.Parse(rawURL)
			if err != nil {
				return err
			}
			state := parsed.Query().Get("state")
			go func() {
				hc := &http.Client{Timeout: 2 * time.Second}
				defer hc.CloseIdleConnections()
				cbURL := redirectURL + "?state=" + url.QueryEscape(state) + "&code=good-cb-code"
				if resp, err := hc.Get(cbURL); err == nil {
					_ = resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	saved, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if saved.RefreshToken != "ref-loopback-ok" {
		t.Fatalf("saved RefreshToken = %q, want ref-loopback-ok", saved.RefreshToken)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestLoginDefaultOpenerCallsStub(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "acc-stub",
			"refresh_token": "ref-stub",
		})
	}))
	defer tokenSrv.Close()

	var called int
	var gotURL string
	prev := openURL
	openURL = func(_ context.Context, rawURL string) error {
		called++
		gotURL = rawURL
		return nil
	}
	t.Cleanup(func() { openURL = prev })

	store := newTestStore(t, "default-opener")
	client := &OAuth2{
		Config: Config{
			Name:         "default-opener",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenSrv.URL + "/token",
			RedirectURL:  "https://redirect.example.com/callback",
			PKCE:         true,
		},
		Store: store,
	}

	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/data",
		Timeout:   2 * time.Second,
		Input:     strings.NewReader("code-stub\n"),
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if called != 1 {
		t.Fatalf("default opener called %d times, want 1", called)
	}
	if !strings.HasPrefix(gotURL, "https://auth.example.com/authorize?") {
		t.Fatalf("default opener URL = %q, want authorize URL", gotURL)
	}
}

func TestLoginRedactsTokenURLQueryInOutput(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "acc-q",
			"refresh_token": "ref-q",
		})
	}))
	defer tokenSrv.Close()

	var out bytes.Buffer
	store := newTestStore(t, "redact-token-query")
	client := &OAuth2{
		Config: Config{
			Name:         "redact-token-query",
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthorizeURL: "https://auth.example.com/authorize",
			TokenURL:     tokenSrv.URL + "/token?key=TOKEN_URL_SECRET_QUERY_VALUE_42",
			RedirectURL:  "https://redirect.example.com/callback",
			PKCE:         true,
		},
		Store: store,
	}

	err := client.Login(context.Background(), LoginOptions{
		TargetURL: "https://api.example.com/data",
		NoBrowser: true,
		Manual:    true,
		Timeout:   2 * time.Second,
		Input:     strings.NewReader("code-q\n"),
		Output:    &out,
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if strings.Contains(out.String(), "TOKEN_URL_SECRET_QUERY_VALUE_42") {
		t.Fatalf("login output leaked token_url query: %s", out.String())
	}
	if !strings.Contains(out.String(), tokenSrv.URL+"/token") {
		t.Fatalf("login output missing token_url path: %s", out.String())
	}
}

func TestCallbackHandlerRejectsDuplicateParams(t *testing.T) {
	const expectedState = "expected-state-123"
	for _, tc := range []struct {
		name  string
		query string
	}{
		{"duplicate state", "state=" + expectedState + "&state=other&code=abc"},
		{"duplicate code", "state=" + expectedState + "&code=abc&code=def"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delivered := false
			h := callbackHandler("/callback", expectedState, newSecretCollector(), func(string, error) {
				delivered = true
			})
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9876/callback?"+tc.query, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
			if delivered {
				t.Fatal("callback delivered result for duplicate query params")
			}
		})
	}
}

func TestParsePastedInputSchemelessAndDuplicates(t *testing.T) {
	const expectedState = "expected-state-xyz"
	for _, tc := range []struct {
		name    string
		input   string
		wantErr bool
		want    string
	}{
		{"schemeless bad state", "127.0.0.1:9876/callback?code=abc&state=wrong", true, ""},
		{"schemeless missing state", "127.0.0.1:9876/callback?code=abc", true, ""},
		{"schemeless state only", "127.0.0.1:9876/callback?state=wrong", true, ""},
		{"schemeless error param", "127.0.0.1:9876/callback?error=access_denied", true, ""},
		{"schemeless valid state", "127.0.0.1:9876/callback?code=abc&state=" + expectedState, false, "abc"},
		{"duplicate state with scheme", "http://127.0.0.1:9876/callback?code=abc&state=" + expectedState + "&state=other", true, ""},
		{"duplicate code with scheme", "http://127.0.0.1:9876/callback?code=abc&code=def&state=" + expectedState, true, ""},
		{"raw code", "plain-auth-code", false, "plain-auth-code"},
		{"bare code with question mark", "bare_abc?def", false, "bare_abc?def"},
		{"bare code with slash and question mark", "bare_4/0AfJohX?xyz", false, "bare_4/0AfJohX?xyz"},
		{"bare code with non-callback query", "bare_code?foo=bar", false, "bare_code?foo=bar"},
		{"bare code with invalid percent escape", "bare_code?bad%zz", false, "bare_code?bad%zz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parsePastedInput(tc.input, expectedState, newSecretCollector())
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parsePastedInput(%q) = %q, want error", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePastedInput(%q) error = %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("parsePastedInput(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
