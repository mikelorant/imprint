package pipeline_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mikelorant/imprint/internal/pipeline"
	"github.com/mikelorant/imprint/internal/tokenstore"
)

func TestMain(m *testing.M) {
	binDir, err := os.MkdirTemp("", "imprint-no-browser-*")
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "setup fake opener dir: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = os.RemoveAll(binDir) }()
	logPath := filepath.Join(binDir, "calls.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$0 $*\" >> " + logPath + "\nexit 1\n"
	for _, name := range []string{"open", "xdg-open"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "write fake %s: %v\n", name, err)
			os.Exit(1)
		}
	}
	prevPath := os.Getenv("PATH")
	_ = os.Setenv("PATH", binDir+string(os.PathListSeparator)+prevPath)
	code := m.Run()
	_ = os.Setenv("PATH", prevPath)
	if data, err := os.ReadFile(logPath); err == nil && len(bytes.TrimSpace(data)) > 0 {
		_, _ = fmt.Fprintf(os.Stderr, "FAIL: test invoked browser opener:\n%s", data)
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

func TestHTTPOAuthLoginFetchAndRefresh(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)

	var (
		mu             sync.Mutex
		gotGrantTypes  []string
		gotRefreshToks []string
		gotAuthHeaders []string
		refreshCallNum atomic.Int32
	)

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Form.Get("action") != "requesttoken" {
			t.Errorf("token param action = %q, want requesttoken", r.Form.Get("action"))
		}
		if r.Form.Get("client_id") != "cid-test" || r.Form.Get("client_secret") != "csec-test" {
			t.Errorf("unexpected client creds in body")
		}
		grant := r.Form.Get("grant_type")
		mu.Lock()
		gotGrantTypes = append(gotGrantTypes, grant)
		if grant == "refresh_token" {
			gotRefreshToks = append(gotRefreshToks, r.Form.Get("refresh_token"))
		}
		mu.Unlock()

		var access, refresh string
		switch grant {
		case "authorization_code":
			access = "access-from-login"
			refresh = "refresh-0"
		case "refresh_token":
			n := refreshCallNum.Add(1)
			access = fmt.Sprintf("access-%d", n)
			refresh = fmt.Sprintf("refresh-%d", n)
		default:
			t.Errorf("unexpected grant_type %q", grant)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 0,
			"body": map[string]any{
				"access_token":  access,
				"refresh_token": refresh,
			},
		})
	}))
	defer tokenSrv.Close()

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuthHeaders = append(gotAuthHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer apiSrv.Close()

	port := freeLoopbackPort(t)
	redirectURL := fmt.Sprintf("http://127.0.0.1:%d/callback", port)

	pkg := newTestPackage(t, fmt.Sprintf(`version: 1
name: http-oauth-e2e
source:
  type: http
  url: ${API_URL}/measure
  method: POST
  form:
    action: getmeas
  timeout: 5s
  auth:
    type: oauth2
    name: mock-oauth
    client_id: ${CLIENT_ID}
    client_secret: ${CLIENT_SECRET}
    authorize_url: https://auth.example.test/authorize
    token_url: %s/oauth2
    redirect_url: %s
    scope: user.metrics
    authorize_params:
      prompt: ${AUTH_PROMPT}
    token_params:
      action: requesttoken
    token_root: body
    token_status_field: status
    token_status_ok: 0
    client_auth: body
    pkce: false
transform:
  type: identity
render:
  type: html
  backend: webengine
  template: index.html
  width: 64
  height: 48
  timeout: 10s
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
`, tokenSrv.URL, redirectURL))

	env := mapEnv(map[string]string{
		"API_URL":       apiSrv.URL,
		"CLIENT_ID":     "cid-test",
		"CLIENT_SECRET": "csec-test",
		"AUTH_PROMPT":   "login",
	})

	var authOut bytes.Buffer
	cbErrCh := make(chan error, 1)
	var gotPrompt string
	err := pipeline.AuthLogin(context.Background(), pipeline.AuthLoginOptions{
		PackageDir: pkg,
		Timeout:    5 * time.Second,
		Output:     &authOut,
		EnvLookup:  env,
		OpenURL: func(_ context.Context, rawURL string) error {
			parsed, err := url.Parse(rawURL)
			if err != nil {
				cbErrCh <- err
				return err
			}
			gotPrompt = parsed.Query().Get("prompt")
			state := parsed.Query().Get("state")
			go func() {
				hc := &http.Client{Timeout: 2 * time.Second}
				defer hc.CloseIdleConnections()
				resp, err := hc.Get(redirectURL + "?state=" + url.QueryEscape(state) + "&code=code-123")
				if err != nil {
					cbErrCh <- err
					return
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					cbErrCh <- fmt.Errorf("callback status = %d", resp.StatusCode)
					return
				}
				cbErrCh <- nil
			}()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("AuthLogin: %v", err)
	}
	if cbErr := <-cbErrCh; cbErr != nil {
		t.Fatalf("callback: %v", cbErr)
	}
	if gotPrompt != "login" {
		t.Fatalf("authorize_params prompt = %q, want login", gotPrompt)
	}
	if strings.Contains(authOut.String(), "csec-test") || strings.Contains(authOut.String(), "refresh-0") {
		t.Fatal("AuthLogin output leaked secret or token")
	}

	// First fetch refreshes refresh-0 -> access-1 / refresh-1.
	raw1, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: pkg,
		EnvLookup:  env,
	})
	if err != nil {
		t.Fatalf("Fetch 1: %v", err)
	}
	if string(raw1) != `{"ok":true}` {
		t.Fatalf("Fetch 1 body = %q", raw1)
	}

	// Second fetch refreshes refresh-1 -> access-2 / refresh-2.
	raw2, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: pkg,
		EnvLookup:  env,
	})
	if err != nil {
		t.Fatalf("Fetch 2: %v", err)
	}
	if string(raw2) != `{"ok":true}` {
		t.Fatalf("Fetch 2 body = %q", raw2)
	}

	mu.Lock()
	defer mu.Unlock()
	if strings.Join(gotGrantTypes, ",") != "authorization_code,refresh_token,refresh_token" {
		t.Fatalf("grant_types = %v", gotGrantTypes)
	}
	if strings.Join(gotRefreshToks, ",") != "refresh-0,refresh-1" {
		t.Fatalf("refresh_tokens = %v", gotRefreshToks)
	}
	if strings.Join(gotAuthHeaders, ",") != "Bearer access-1,Bearer access-2" {
		t.Fatalf("Authorization headers = %v", gotAuthHeaders)
	}
}

func TestHTTPOAuthOriginMismatchRefused(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	var tokenHits, apiHits atomic.Int32
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "acc",
			"refresh_token": "ref",
		})
	}))
	defer tokenSrv.Close()

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer apiSrv.Close()

	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer otherSrv.Close()

	pkg := newTestPackage(t, fmt.Sprintf(`version: 1
name: http-oauth-pin
source:
  type: http
  url: ${API_URL}/data
  auth:
    type: oauth2
    name: pin-test
    client_id: cid
    client_secret: csec
    authorize_url: https://auth.example.test/authorize
    token_url: %s/token
    redirect_url: http://127.0.0.1:9876/callback
transform:
  type: identity
render:
  type: html
  backend: webengine
  template: index.html
  width: 64
  height: 48
  timeout: 10s
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
`, tokenSrv.URL))

	// Save a record pinned to apiSrv.URL.
	store, err := tokenstore.New("pin-test")
	if err != nil {
		t.Fatalf("tokenstore.New: %v", err)
	}
	if err := store.Save(context.Background(), tokenstore.Record{
		RefreshToken: "ref-saved",
		APIOrigin:    apiSrv.URL,
		TokenURL:     tokenSrv.URL + "/token",
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	_, err = pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: pkg,
		EnvLookup:  mapEnv(map[string]string{"API_URL": otherSrv.URL}),
	})
	assertStage(t, err, pipeline.StageAcquire)
	if !errors.Is(err, tokenstore.ErrOriginMismatch) {
		t.Fatalf("error = %v, want tokenstore.ErrOriginMismatch", err)
	}
	if tokenHits.Load() != 0 || apiHits.Load() != 0 {
		t.Fatalf("hits = (token=%d, api=%d), want (0, 0)", tokenHits.Load(), apiHits.Load())
	}
}

func TestHTTPOAuthFixtureAndValidateSkipTokenStore(t *testing.T) {
	// Point XDG_STATE_HOME to a regular file so any attempt to use the token
	// store directory would fail immediately.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	t.Setenv("XDG_STATE_HOME", blocker)

	pkg := newTestPackage(t, `version: 1
name: http-oauth-offline
source:
  type: http
  url: ${UNSET_API_URL}
  auth:
    type: oauth2
    name: offline-auth
    client_id: ${UNSET_CID}
    client_secret: ${UNSET_CSEC}
    authorize_url: https://auth.example.test/authorize
    token_url: https://auth.example.test/token
transform:
  type: jq
  file: transform.jq
render:
  type: html
  backend: webengine
  template: index.html
  width: 64
  height: 48
  timeout: 10s
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
`)

	emptyEnv := mapEnv(map[string]string{})
	if err := pipeline.Validate(context.Background(), pkg); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if _, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir:  pkg,
		FixturePath: "fixtures/withings-measures.json",
		EnvLookup:   emptyEnv,
	}); err != nil {
		t.Fatalf("Fetch fixture: %v", err)
	}
}

func TestAuthLoginRejectsNonOAuthSource(t *testing.T) {
	filePkg := newTestPackage(t, `version: 1
name: file-pkg
source:
  type: file
  path: fixtures/withings-measures.json
transform:
  type: identity
render:
  type: html
  backend: webengine
  template: index.html
  width: 64
  height: 48
  timeout: 10s
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
`)
	if err := pipeline.AuthLogin(context.Background(), pipeline.AuthLoginOptions{PackageDir: filePkg}); err == nil {
		t.Fatal("expected error for file source")
	}

	httpNoAuthPkg := newTestPackage(t, `version: 1
name: http-no-auth
source:
  type: http
  url: https://api.example.test/data
transform:
  type: identity
render:
  type: html
  backend: webengine
  template: index.html
  width: 64
  height: 48
  timeout: 10s
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
`)
	if err := pipeline.AuthLogin(context.Background(), pipeline.AuthLoginOptions{PackageDir: httpNoAuthPkg}); err == nil {
		t.Fatal("expected error for http source without auth")
	}
}
