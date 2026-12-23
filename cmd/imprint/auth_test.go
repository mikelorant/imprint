package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMain(m *testing.M) {
	binDir, err := os.MkdirTemp("", "imprint-cli-no-browser-*")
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

func TestAuthUsageText(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"--help"}, []string{"auth"}},
		{[]string{"auth", "--help"}, []string{"login"}},
		{[]string{"auth", "login", "--help"}, []string{"--no-browser", "--manual", "--timeout"}},
	} {
		var stdout, stderr bytes.Buffer
		code := execute(context.Background(), tc.args, strings.NewReader(""), &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("%v exit = %d, stderr = %s", tc.args, code, stderr.String())
		}
		for _, w := range tc.want {
			if !strings.Contains(stdout.String(), w) {
				t.Fatalf("%v output missing %q:\n%s", tc.args, w, stdout.String())
			}
		}
	}
}

func TestAuthLoginRejectsMissingAuth(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, tc := range []struct {
		name   string
		source string
	}{
		{"file", "source:\n  type: file\n  path: input.json"},
		{"http-no-auth", "source:\n  type: http\n  url: https://api.example.test/data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := t.TempDir()
			writePackageFile(t, pkg, "index.html", "<!doctype html><html><body></body></html>")
			writePackageFile(t, pkg, "pipeline.yaml", fmt.Sprintf(`version: 1
name: %s
%s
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
`, tc.name, tc.source))

			var stdout, stderr bytes.Buffer
			code := execute(context.Background(), []string{"auth", "login", "--manual", pkg}, strings.NewReader("code\n"), &stdout, &stderr)
			if code != exitError {
				t.Fatalf("exit = %d, want %d", code, exitError)
			}
			if !strings.Contains(stderr.String(), "no http source with auth") {
				t.Fatalf("stderr = %q, want message about missing http source with auth", stderr.String())
			}
		})
	}
}

func TestAuthLoginRejectsNegativeTimeout(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	code := execute(context.Background(), []string{"auth", "login", "--timeout", "-1s", t.TempDir()}, strings.NewReader(""), &stdout, &stderr)
	if code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
	if !strings.Contains(stderr.String(), "negative") {
		t.Fatalf("stderr = %q, want message about negative timeout", stderr.String())
	}
}

func TestAuthLoginManualThenFetch(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	const (
		secretClient  = "cli_client_secret_xyz"
		loginRefresh  = "cli_refresh_token_0"
		rotatedRef    = "cli_refresh_token_1"
		rotatedAccess = "cli_access_token_1"
	)

	var refreshHits atomic.Int32
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "cli_access_token_0",
				"refresh_token": loginRefresh,
			})
		case "refresh_token":
			refreshHits.Add(1)
			if r.Form.Get("refresh_token") != loginRefresh {
				t.Errorf("refresh_token = %q, want %q", r.Form.Get("refresh_token"), loginRefresh)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  rotatedAccess,
				"refresh_token": rotatedRef,
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer tokenSrv.Close()

	var gotAuth string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer apiSrv.Close()

	t.Setenv("TEST_CLI_CLIENT_ID", "cli-cid")
	t.Setenv("TEST_CLI_CLIENT_SECRET", secretClient)

	pkg := t.TempDir()
	writePackageFile(t, pkg, "index.html", "<!doctype html><html><body></body></html>")
	writePackageFile(t, pkg, "pipeline.yaml", fmt.Sprintf(`version: 1
name: cli-auth-e2e
source:
  type: http
  url: %s/data
  auth:
    type: oauth2
    name: cli-oauth
    client_id: ${TEST_CLI_CLIENT_ID}
    client_secret: ${TEST_CLI_CLIENT_SECRET}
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
`, apiSrv.URL, tokenSrv.URL))

	var stdout, stderr bytes.Buffer
	code := execute(context.Background(), []string{"auth", "login", "--no-browser", "--manual", "--timeout", "5s", pkg}, strings.NewReader("manual-code-1\n"), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("auth login exit = %d, stderr = %s", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("auth login wrote to stdout: %q", stdout.String())
	}
	for _, secret := range []string{secretClient, loginRefresh, "cli_access_token_0"} {
		if strings.Contains(stderr.String(), secret) {
			t.Fatalf("auth login stderr leaked secret %q", secret)
		}
	}

	stdout.Reset()
	stderr.Reset()
	code = execute(context.Background(), []string{"fetch", pkg}, strings.NewReader(""), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("fetch exit = %d, stderr = %s", code, stderr.String())
	}
	if stdout.String() != `{"ok":true}` {
		t.Fatalf("fetch stdout = %q, want %q", stdout.String(), `{"ok":true}`)
	}
	if gotAuth != "Bearer "+rotatedAccess {
		t.Fatalf("Authorization = %q, want %q", gotAuth, "Bearer "+rotatedAccess)
	}
	if refreshHits.Load() != 1 {
		t.Fatalf("refresh hits = %d, want 1", refreshHits.Load())
	}
}
