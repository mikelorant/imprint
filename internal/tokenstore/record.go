// Package tokenstore persists OAuth refresh tokens with strict filesystem
// permissions, origin pinning, and inter-process locking.
package tokenstore

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

var (
	// ErrOriginMismatch reports that a record's approved API origin does not
	// match the requested origin.
	ErrOriginMismatch = errors.New("tokenstore: API origin does not match approved origin")
	// ErrTokenURLMismatch reports that a record's approved token URL does not
	// match the requested token URL.
	ErrTokenURLMismatch = errors.New("tokenstore: token URL does not match approved token URL")
)

// Record holds an OAuth refresh token bound to a single API origin and token
// endpoint. String and GoString redact RefreshToken so formatting a Record
// never leaks the secret.
type Record struct {
	RefreshToken string    `json:"refresh_token"`
	APIOrigin    string    `json:"api_origin"`
	TokenURL     string    `json:"token_url"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// String returns a redacted summary of r.
func (r Record) String() string {
	return fmt.Sprintf("Record{RefreshToken:[redacted], APIOrigin:%q, TokenURL:%q, CreatedAt:%s, UpdatedAt:%s}",
		r.APIOrigin, r.TokenURL, formatTime(r.CreatedAt), formatTime(r.UpdatedAt))
}

// GoString returns a redacted Go-syntax summary of r.
func (r Record) GoString() string {
	return r.String()
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// Validate checks that r has a non-empty refresh token and valid API origin and
// token URL, without echoing the refresh token in any error.
func (r Record) Validate() error {
	if strings.TrimSpace(r.RefreshToken) == "" {
		return errors.New("tokenstore: refresh token is empty")
	}
	if _, err := NormalizeOrigin(r.APIOrigin); err != nil {
		return fmt.Errorf("tokenstore: invalid API origin: %w", err)
	}
	if _, err := NormalizeTokenURL(r.TokenURL); err != nil {
		return fmt.Errorf("tokenstore: invalid token URL: %w", err)
	}
	return nil
}

// CheckEndpoint refuses a request whose API origin or token URL differs from
// the approved values stored in r.
func (r Record) CheckEndpoint(apiOrigin, tokenURL string) error {
	storedOrigin, err := NormalizeOrigin(r.APIOrigin)
	if err != nil {
		return fmt.Errorf("tokenstore: stored API origin: %w", err)
	}
	wantOrigin, err := NormalizeOrigin(apiOrigin)
	if err != nil {
		return fmt.Errorf("tokenstore: requested API origin: %w", err)
	}
	if storedOrigin != wantOrigin {
		return fmt.Errorf("%w: got %q, approved %q", ErrOriginMismatch, wantOrigin, storedOrigin)
	}

	storedTokenURL, err := NormalizeTokenURL(r.TokenURL)
	if err != nil {
		return fmt.Errorf("tokenstore: stored token URL: %w", err)
	}
	wantTokenURL, err := NormalizeTokenURL(tokenURL)
	if err != nil {
		return fmt.Errorf("tokenstore: requested token URL: %w", err)
	}
	if storedTokenURL != wantTokenURL {
		wantOrigin, wantErr := tokenURLOrigin(wantTokenURL)
		storedOrigin, storedErr := tokenURLOrigin(storedTokenURL)
		if wantErr == nil && storedErr == nil && wantOrigin != storedOrigin {
			return fmt.Errorf("%w: got origin %q, approved origin %q", ErrTokenURLMismatch, wantOrigin, storedOrigin)
		}
		return ErrTokenURLMismatch
	}
	return nil
}

func tokenURLOrigin(raw string) (string, error) {
	u, err := parseEndpointURL(raw)
	if err != nil {
		return "", err
	}
	return formatOrigin(u), nil
}

// NormalizeOrigin parses raw as an http or https origin and returns its
// canonical "scheme://host[:port]" form, omitting default ports (80 for http,
// 443 for https). Paths, queries, fragments, and userinfo are rejected.
func NormalizeOrigin(raw string) (string, error) {
	u, err := parseEndpointURL(raw)
	if err != nil {
		return "", err
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("origin must not include a path")
	}
	if u.RawQuery != "" {
		return "", errors.New("origin must not include a query")
	}
	return formatOrigin(u), nil
}

// NormalizeTokenURL parses raw as an http or https URL without userinfo or
// fragment and normalizes its scheme, host case, and default port.
func NormalizeTokenURL(raw string) (string, error) {
	u, err := parseEndpointURL(raw)
	if err != nil {
		return "", err
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = canonicalHost(u)
	return u.String(), nil
}

func parseEndpointURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("URL is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("URL could not be parsed")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("URL scheme must be http or https")
	}
	host := u.Hostname()
	if host == "" || (!strings.Contains(host, ":") && strings.TrimSuffix(host, ".") == "") {
		return nil, errors.New("URL host is empty")
	}
	if u.User != nil {
		return nil, errors.New("URL must not include userinfo")
	}
	if u.Fragment != "" {
		return nil, errors.New("URL must not include a fragment")
	}
	u.Scheme = scheme
	return u, nil
}

func formatOrigin(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + canonicalHost(u)
}

func canonicalHost(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if !strings.Contains(host, ":") {
		host = strings.TrimSuffix(host, ".")
	}
	port := u.Port()
	if port == "" || (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		if strings.Contains(host, ":") {
			return "[" + host + "]"
		}
		return host
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]:" + port
	}
	return host + ":" + port
}
