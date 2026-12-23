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
	"strings"
	"testing"
	"time"
)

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
			t.Fatalf("ParseForm: %v", err)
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
			t.Fatalf("ParseForm: %v", err)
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
