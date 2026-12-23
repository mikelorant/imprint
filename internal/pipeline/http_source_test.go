package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mikelorant/imprint/internal/pipeline"
	"github.com/mikelorant/imprint/internal/source"
)

func TestHTTPGetFetch(t *testing.T) {
	const secretToken = "tok_super_secret_get_123"
	const secretQuery = "qry_super_secret_get_456"

	var gotMethod, gotAuth, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotAuth = r.Header.Get("X-Api-Key")
		gotQuery = r.URL.Query().Get("token")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	pkg := newTestPackage(t, `version: 1
name: http-get
source:
  type: http
  url: ${API_URL}/v1/data
  method: GET
  headers:
    X-Api-Key: ${API_KEY}
  query:
    token: ${API_QUERY}
  timeout: 5s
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

	raw, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: pkg,
		EnvLookup: mapEnv(map[string]string{
			"API_URL":   srv.URL,
			"API_KEY":   secretToken,
			"API_QUERY": secretQuery,
		}),
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if string(raw) != `{"ok":true}` {
		t.Fatalf("body = %q, want %q", raw, `{"ok":true}`)
	}
	if gotMethod != http.MethodGet {
		t.Fatalf("method = %q, want GET", gotMethod)
	}
	if gotAuth != secretToken {
		t.Fatalf("X-Api-Key = %q, want %q", gotAuth, secretToken)
	}
	if gotQuery != secretQuery {
		t.Fatalf("query token = %q, want %q", gotQuery, secretQuery)
	}
}

func TestHTTPPostFormFetch(t *testing.T) {
	var gotMethod, gotCT, gotAction, gotSecret string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotCT = r.Header.Get("Content-Type")
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		gotAction = r.Form.Get("action")
		gotSecret = r.Form.Get("key")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	pkg := newTestPackage(t, fmt.Sprintf(`version: 1
name: http-form
source:
  type: http
  url: %s/measure
  method: POST
  form:
    action: getmeas
    key: ${FORM_KEY}
  max_bytes: 1024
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
`, srv.URL))

	raw, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: pkg,
		EnvLookup:  mapEnv(map[string]string{"FORM_KEY": "form_val_secret"}),
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if string(raw) != `{"ok":true}` {
		t.Fatalf("body = %q, want %q", raw, `{"ok":true}`)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q, want POST", gotMethod)
	}
	if gotCT != "application/x-www-form-urlencoded" {
		t.Fatalf("Content-Type = %q, want application/x-www-form-urlencoded", gotCT)
	}
	if gotAction != "getmeas" || gotSecret != "form_val_secret" {
		t.Fatalf("form = (action=%q, key=%q), want (getmeas, form_val_secret)", gotAction, gotSecret)
	}
}

func TestHTTPPostJSONFetch(t *testing.T) {
	var gotCT string
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	pkg := newTestPackage(t, fmt.Sprintf(`version: 1
name: http-json
source:
  type: http
  url: %s/query
  method: POST
  json:
    nested:
      token: ${JSON_TOKEN}
    limit: 5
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
`, srv.URL))

	if _, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: pkg,
		EnvLookup:  mapEnv(map[string]string{"JSON_TOKEN": "json_tok_secret"}),
	}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if gotCT != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", gotCT)
	}
	nested, ok := gotPayload["nested"].(map[string]any)
	if !ok || nested["token"] != "json_tok_secret" {
		t.Fatalf("payload = %#v, want nested.token=json_tok_secret", gotPayload)
	}
}

func TestHTTPMaxBytesExceeded(t *testing.T) {
	const secret = "maxbytes_secret_value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 64))
	}))
	defer srv.Close()

	pkg := newTestPackage(t, fmt.Sprintf(`version: 1
name: http-max-bytes
source:
  type: http
  url: %s/secret-path
  headers:
    X-Secret: %s
  max_bytes: 16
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
`, srv.URL, secret))

	_, err := pipeline.Fetch(context.Background(), pipeline.Options{PackageDir: pkg})
	assertStage(t, err, pipeline.StageAcquire)
	if !errors.Is(err, source.ErrTooLarge) {
		t.Fatalf("error = %v, want source.ErrTooLarge", err)
	}
	if strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked URL or secret: %v", err)
	}
}

func TestHTTPCallerCanceled(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	pkg := newTestPackage(t, fmt.Sprintf(`version: 1
name: http-cancel
source:
  type: http
  url: %s/wait
  timeout: 5s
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
`, srv.URL))

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := pipeline.Fetch(ctx, pipeline.Options{PackageDir: pkg})
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("server handler did not start")
	}
	cancel()
	err := <-errCh
	assertStage(t, err, pipeline.StageAcquire)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestHTTPTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	pkg := newTestPackage(t, fmt.Sprintf(`version: 1
name: http-timeout
source:
  type: http
  url: %s/slow
  timeout: 80ms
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
`, srv.URL))

	_, err := pipeline.Fetch(context.Background(), pipeline.Options{PackageDir: pkg})
	assertStage(t, err, pipeline.StageAcquire)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context.DeadlineExceeded", err)
	}
}

func TestHTTPFixtureAndValidateIsolation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "must not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	pkg := newTestPackage(t, `version: 1
name: http-offline
source:
  type: http
  url: ${UNSET_API_URL}
  headers:
    X-Custom: ${UNSET_HEADER}
  auth:
    type: oauth2
    name: test-auth
    client_id: ${UNSET_CLIENT_ID}
    client_secret: ${UNSET_CLIENT_SECRET}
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
	raw, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir:  pkg,
		FixturePath: "fixtures/withings-measures.json",
		EnvLookup:   emptyEnv,
	})
	if err != nil {
		t.Fatalf("Fetch fixture: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("fixture fetch returned empty bytes")
	}
	outPath := filepath.Join(t.TempDir(), "preview.png")
	if err := pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  pkg,
		FixturePath: "fixtures/withings-measures.json",
		EnvLookup:   emptyEnv,
	}, true, outPath); err != nil {
		t.Fatalf("Run dry-run fixture: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("server hits = %d, want 0", hits.Load())
	}
}

func TestHTTPAuthNotLoggedIn(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "must not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	const secretClient = "client_secret_must_not_leak"
	pkg := newTestPackage(t, fmt.Sprintf(`version: 1
name: http-auth-unwired
source:
  type: http
  url: %s/private
  auth:
    type: oauth2
    name: test-auth
    client_id: ${UNSET_CLIENT_ID}
    client_secret: ${CLIENT_SECRET}
    authorize_url: https://auth.example.test/authorize
    token_url: https://auth.example.test/token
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
`, srv.URL))

	_, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: pkg,
		EnvLookup:  mapEnv(map[string]string{"CLIENT_SECRET": secretClient}),
	})
	assertStage(t, err, pipeline.StageAcquire)
	wantCmd := "imprint auth login " + pkg
	if !strings.Contains(err.Error(), wantCmd) {
		t.Fatalf("error = %v, want %q", err, wantCmd)
	}
	if strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), secretClient) {
		t.Fatalf("error leaked URL or secret: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("server hits = %d, want 0", hits.Load())
	}
}

func TestHTTPMissingEnvNoSecretLeak(t *testing.T) {
	const secretURL = "http://127.0.0.1:9999/secret-endpoint"
	pkg := newTestPackage(t, fmt.Sprintf(`version: 1
name: http-missing-env
source:
  type: http
  url: %s
  headers:
    X-Api-Key: ${MISSING_API_KEY}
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
`, secretURL))

	_, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: pkg,
		EnvLookup:  mapEnv(map[string]string{}),
	})
	assertStage(t, err, pipeline.StageAcquire)
	if strings.Contains(err.Error(), secretURL) {
		t.Fatalf("error leaked URL: %v", err)
	}
	if !strings.Contains(err.Error(), "MISSING_API_KEY") {
		t.Fatalf("error = %v, want missing variable name MISSING_API_KEY", err)
	}
}
