package oauth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mikelorant/imprint/internal/tokenstore"
)

const (
	// DefaultRedirectURL is used when Config.RedirectURL is empty.
	DefaultRedirectURL = "http://127.0.0.1:9876/callback"
	// DefaultLoginTimeout bounds waiting for an interactive callback or pasted code.
	DefaultLoginTimeout = 3 * time.Minute
	// DefaultTokenTimeout bounds each token-endpoint HTTP exchange.
	DefaultTokenTimeout = 15 * time.Second
)

// ClientAuthMethod selects how client credentials are sent to TokenURL.
type ClientAuthMethod string

const (
	// ClientAuthBody sends client_id and client_secret in the form body.
	ClientAuthBody ClientAuthMethod = "body"
	// ClientAuthBasic sends client credentials in an HTTP Basic Authorization header.
	ClientAuthBasic ClientAuthMethod = "basic"
)

// StatusExpectation checks a dot-separated JSON field on HTTP 200 token responses.
type StatusExpectation struct {
	Field string // empty disables the check
	Value any    // exact int, int64, string, or bool value required
}

// Config holds the expanded, validated configuration for one OAuth 2.0 login.
type Config struct {
	Name            string
	ClientID        string
	ClientSecret    string
	AuthorizeURL    string
	TokenURL        string
	RedirectURL     string
	Scope           string
	AuthorizeParams map[string]string
	TokenParams     map[string]string
	TokenRoot       string // optional dot-path to the token object (e.g. "body")
	StatusCheck     StatusExpectation
	ClientAuth      ClientAuthMethod
	PKCE            bool
	Timeout         time.Duration
}

// OAuth2 performs interactive OAuth 2.0 login and refresh-every-run request
// authorization backed by internal/tokenstore.
type OAuth2 struct {
	Config    Config
	Store     *tokenstore.Store // nil resolves tokenstore.New(Config.Name)
	Transport http.RoundTripper // nil uses cloned http.DefaultTransport with TLS >= 1.2
	Now       func() time.Time  // nil uses time.Now
}

// New validates cfg and returns an OAuth2 client using store (or the default
// tokenstore for cfg.Name when store is nil).
func New(cfg Config, store *tokenstore.Store) (*OAuth2, error) {
	if _, err := validateConfig(cfg, store != nil); err != nil {
		return nil, err
	}
	return &OAuth2{Config: cfg, Store: store}, nil
}

// Authorize refreshes the saved OAuth 2.0 token for req.URL's origin and sets
// the Authorization: Bearer header on req. It refuses any request whose origin
// or configured token URL differs from the saved record before contacting the
// token endpoint. It matches source.HTTP's Authorize hook signature.
func (o *OAuth2) Authorize(ctx context.Context, req *http.Request) error {
	if req == nil || req.URL == nil {
		return errors.New("oauth: request or request URL is nil")
	}
	accessToken, err := o.Token(ctx, req.URL.String())
	if err != nil {
		return err
	}
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	return nil
}

// Token refreshes the saved refresh token under the store's exclusive lock,
// checks origin and token URL bindings before contacting TokenURL, persists
// any rotated refresh token before returning, and returns the new access token.
func (o *OAuth2) Token(ctx context.Context, targetURL string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("oauth: %w", err)
	}
	cfg, err := validateConfig(o.Config, o.Store != nil)
	if err != nil {
		return "", err
	}
	origin, err := CanonicalOrigin(targetURL)
	if err != nil {
		return "", fmt.Errorf("oauth: invalid target URL: %w", err)
	}
	store, err := o.resolveStore(cfg.Name)
	if err != nil {
		return "", err
	}

	var accessToken string
	_, err = store.Update(ctx, func(ctx context.Context, current tokenstore.Record) (tokenstore.Record, error) {
		if err := current.CheckEndpoint(origin, cfg.tokenURL); err != nil {
			return tokenstore.Record{}, fmt.Errorf("oauth: %w", err)
		}

		secrets := o.baseSecrets(cfg)
		secrets.addEncoded(1, current.RefreshToken)

		params := url.Values{}
		params.Set("grant_type", "refresh_token")
		params.Set("refresh_token", current.RefreshToken)

		tokens, err := o.exchangeToken(ctx, cfg, params, secrets)
		if err != nil {
			return tokenstore.Record{}, err
		}

		nextRefresh := tokens.refreshToken
		if nextRefresh == "" {
			nextRefresh = current.RefreshToken
		}
		accessToken = tokens.accessToken

		now := o.now().UTC()
		return tokenstore.Record{
			RefreshToken: nextRefresh,
			APIOrigin:    origin,
			TokenURL:     cfg.tokenURL,
			CreatedAt:    current.CreatedAt,
			UpdatedAt:    now,
		}, nil
	})
	if err != nil {
		// Never return or use the new access token when saving the record failed.
		return "", err
	}
	return accessToken, nil
}

type validatedConfig struct {
	Name            string
	ClientID        string
	ClientSecret    string
	authorizeURL    string
	tokenURL        string
	redirectURL     string
	Scope           string
	AuthorizeParams map[string]string
	TokenParams     map[string]string
	tokenRoot       []string
	statusField     []string
	statusValue     any
	clientAuth      ClientAuthMethod
	PKCE            bool
	timeout         time.Duration
}

var reservedAuthorizeParams = map[string]struct{}{
	"response_type":         {},
	"client_id":             {},
	"redirect_uri":          {},
	"state":                 {},
	"scope":                 {},
	"code_challenge":        {},
	"code_challenge_method": {},
}

var reservedTokenParams = map[string]struct{}{
	"grant_type":    {},
	"code":          {},
	"redirect_uri":  {},
	"refresh_token": {},
	"client_id":     {},
	"client_secret": {},
	"code_verifier": {},
}

func validateConfig(cfg Config, hasStore bool) (validatedConfig, error) {
	if !hasStore {
		if err := tokenstore.ValidateName(cfg.Name); err != nil {
			return validatedConfig{}, fmt.Errorf("oauth: %w", err)
		}
	}
	if cfg.ClientID == "" {
		return validatedConfig{}, errors.New("oauth: client ID is required")
	}

	authURL, err := CanonicalTokenURL(cfg.AuthorizeURL)
	if err != nil {
		return validatedConfig{}, fmt.Errorf("oauth: invalid authorize URL: %w", err)
	}
	tokURL, err := CanonicalTokenURL(cfg.TokenURL)
	if err != nil {
		return validatedConfig{}, fmt.Errorf("oauth: invalid token URL: %w", err)
	}

	rawRedirect := cfg.RedirectURL
	if rawRedirect == "" {
		rawRedirect = DefaultRedirectURL
	}
	redirectURL, err := CanonicalRedirectURL(rawRedirect)
	if err != nil {
		return validatedConfig{}, fmt.Errorf("oauth: invalid redirect URL: %w", err)
	}

	clientAuth := cfg.ClientAuth
	if clientAuth == "" {
		clientAuth = ClientAuthBody
	}
	switch clientAuth {
	case ClientAuthBody:
	case ClientAuthBasic:
		if cfg.ClientSecret == "" {
			return validatedConfig{}, errors.New("oauth: client secret is required when client_auth is basic")
		}
	default:
		return validatedConfig{}, errors.New("oauth: client_auth must be body or basic")
	}

	if !cfg.PKCE && cfg.ClientSecret == "" {
		return validatedConfig{}, errors.New("oauth: PKCE cannot be disabled without a client secret")
	}

	for k := range cfg.AuthorizeParams {
		if _, reserved := reservedAuthorizeParams[strings.ToLower(k)]; reserved {
			return validatedConfig{}, fmt.Errorf("oauth: authorize_params must not set reserved parameter %q", k)
		}
	}
	for k := range cfg.TokenParams {
		if _, reserved := reservedTokenParams[strings.ToLower(k)]; reserved {
			return validatedConfig{}, fmt.Errorf("oauth: token_params must not set reserved parameter %q", k)
		}
	}

	var tokenRoot []string
	if cfg.TokenRoot != "" {
		tokenRoot, err = parseDotPath(cfg.TokenRoot)
		if err != nil {
			return validatedConfig{}, fmt.Errorf("oauth: invalid token_root: %w", err)
		}
	}

	var statusField []string
	var statusValue any
	if cfg.StatusCheck.Field != "" || cfg.StatusCheck.Value != nil {
		if cfg.StatusCheck.Field == "" || cfg.StatusCheck.Value == nil {
			return validatedConfig{}, errors.New("oauth: status check field and value must both be set")
		}
		statusField, err = parseDotPath(cfg.StatusCheck.Field)
		if err != nil {
			return validatedConfig{}, fmt.Errorf("oauth: invalid status check field: %w", err)
		}
		switch v := cfg.StatusCheck.Value.(type) {
		case int:
			statusValue = int64(v)
		case int64, string, bool:
			statusValue = v
		default:
			return validatedConfig{}, errors.New("oauth: status check value must be int, int64, string, or bool")
		}
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTokenTimeout
	}

	return validatedConfig{
		Name:            cfg.Name,
		ClientID:        cfg.ClientID,
		ClientSecret:    cfg.ClientSecret,
		authorizeURL:    authURL,
		tokenURL:        tokURL,
		redirectURL:     redirectURL,
		Scope:           cfg.Scope,
		AuthorizeParams: cfg.AuthorizeParams,
		TokenParams:     cfg.TokenParams,
		tokenRoot:       tokenRoot,
		statusField:     statusField,
		statusValue:     statusValue,
		clientAuth:      clientAuth,
		PKCE:            cfg.PKCE,
		timeout:         timeout,
	}, nil
}

func parseDotPath(path string) ([]string, error) {
	if path == "" || strings.HasPrefix(path, ".") || strings.HasSuffix(path, ".") {
		return nil, errors.New("path must not be empty or start/end with '.'")
	}
	parts := strings.Split(path, ".")
	for _, p := range parts {
		if p == "" {
			return nil, errors.New("path must not contain empty segments")
		}
	}
	return parts, nil
}

func (o *OAuth2) resolveStore(name string) (*tokenstore.Store, error) {
	if o.Store != nil {
		return o.Store, nil
	}
	store, err := tokenstore.New(name)
	if err != nil {
		return nil, fmt.Errorf("oauth: %w", err)
	}
	return store, nil
}

func (o *OAuth2) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o *OAuth2) baseSecrets(cfg validatedConfig) *secretCollector {
	s := newSecretCollector()
	s.addEncoded(1, cfg.ClientID, cfg.ClientSecret)
	s.addURL(cfg.authorizeURL)
	s.addURL(cfg.tokenURL)
	for _, v := range cfg.TokenParams {
		s.addEncoded(minSecretSegment, v)
	}
	for _, v := range cfg.AuthorizeParams {
		s.addEncoded(minSecretSegment, v)
	}
	return s
}

func (o *OAuth2) httpClient() *http.Client {
	transport := o.Transport
	if transport == nil {
		cloned := http.DefaultTransport.(*http.Transport).Clone()
		if cloned.TLSClientConfig == nil {
			cloned.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		} else {
			cloned.TLSClientConfig.MinVersion = max(cloned.TLSClientConfig.MinVersion, tls.VersionTLS12)
		}
		transport = cloned
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type tokenResult struct {
	accessToken  string
	refreshToken string
}

func (o *OAuth2) exchangeToken(ctx context.Context, cfg validatedConfig, params url.Values, secrets *secretCollector) (tokenResult, error) {
	ctx, cancel := context.WithTimeout(ctx, cfg.timeout)
	defer cancel()

	// Apply extra token_params in deterministic order. Reserved keys were rejected during validation.
	keys := make([]string, 0, len(cfg.TokenParams))
	for k := range cfg.TokenParams {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		params.Set(k, cfg.TokenParams[k])
	}

	if cfg.clientAuth == ClientAuthBody {
		params.Set("client_id", cfg.ClientID)
		if cfg.ClientSecret != "" {
			params.Set("client_secret", cfg.ClientSecret)
		}
	}

	encoded := params.Encode()
	secrets.add(1, encoded)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.tokenURL, strings.NewReader(encoded))
	if err != nil {
		return tokenResult{}, errors.New("oauth: cannot build token request")
	}
	// Prevent any transport-level request body replay.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if cfg.clientAuth == ClientAuthBasic {
		// RFC 6749 §2.3.1 requires form-urlencoded escaping before Basic encoding.
		req.SetBasicAuth(url.QueryEscape(cfg.ClientID), url.QueryEscape(cfg.ClientSecret))
		authHeader := req.Header.Get("Authorization")
		secrets.add(1, authHeader)
		if bare, ok := strings.CutPrefix(authHeader, "Basic "); ok && bare != "" {
			secrets.add(1, bare)
		}
	}

	resp, err := o.httpClient().Do(req)
	if err != nil {
		return tokenResult{}, transportError(ctx, err, secrets.list())
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return tokenResult{}, fmt.Errorf("oauth: token endpoint redirected (status %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return tokenResult{}, statusError(resp, secrets.list())
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, responseBodyLimit+1))
	if err != nil {
		return tokenResult{}, transportError(ctx, err, secrets.list())
	}
	if len(body) > responseBodyLimit {
		return tokenResult{}, errors.New("oauth: token response exceeds size limit")
	}

	return parseTokenResponse(body, cfg, secrets)
}

func parseTokenResponse(body []byte, cfg validatedConfig, secrets *secretCollector) (tokenResult, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return tokenResult{}, errors.New("oauth: token response is not valid JSON")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return tokenResult{}, errors.New("oauth: token response contains trailing data")
	}

	rootObj, ok := root.(map[string]any)
	if !ok {
		return tokenResult{}, errors.New("oauth: token response must be a JSON object")
	}

	// Add any returned token strings to the secret list before building errors.
	collectTokenSecrets(rootObj, cfg.tokenRoot, secrets)
	secretList := secrets.list()

	if len(cfg.statusField) > 0 {
		got, found := lookupPath(rootObj, cfg.statusField)
		if !found {
			return tokenResult{}, fmt.Errorf("oauth: token response missing status field %q", strings.Join(cfg.statusField, "."))
		}
		if !matchesStatusValue(got, cfg.statusValue) {
			detail := excerpt(extractErrorText(rootObj), secretList, false)
			if detail != "" {
				return tokenResult{}, fmt.Errorf("oauth: token endpoint returned status %s: %s", formatStatusValue(got, secretList), detail)
			}
			return tokenResult{}, fmt.Errorf("oauth: token endpoint returned unexpected status %s", formatStatusValue(got, secretList))
		}
	}

	if errCode, hasErr := rootObj["error"]; hasErr && errCode != nil {
		if s, ok := errCode.(string); ok && s != "" {
			msg := fmt.Sprintf("oauth: token endpoint error: %s", excerpt(s, secretList, false))
			if desc := extractErrorText(rootObj); desc != "" && desc != s {
				msg += ": " + excerpt(desc, secretList, false)
			}
			return tokenResult{}, errors.New(msg)
		}
	}

	tokenObj := rootObj
	if len(cfg.tokenRoot) > 0 {
		val, found := lookupPath(rootObj, cfg.tokenRoot)
		if !found {
			return tokenResult{}, fmt.Errorf("oauth: token response missing %q", strings.Join(cfg.tokenRoot, "."))
		}
		obj, ok := val.(map[string]any)
		if !ok {
			return tokenResult{}, fmt.Errorf("oauth: token response field %q must be an object", strings.Join(cfg.tokenRoot, "."))
		}
		tokenObj = obj
	}

	accessToken, ok := tokenObj["access_token"].(string)
	if !ok || accessToken == "" {
		return tokenResult{}, errors.New("oauth: token response missing access_token")
	}
	secrets.add(1, accessToken)

	var refreshToken string
	if rawRefresh, exists := tokenObj["refresh_token"]; exists && rawRefresh != nil {
		rt, ok := rawRefresh.(string)
		if !ok {
			return tokenResult{}, errors.New("oauth: token response refresh_token must be a string")
		}
		refreshToken = rt
		if rt != "" {
			secrets.add(1, rt)
		}
	}

	return tokenResult{
		accessToken:  accessToken,
		refreshToken: refreshToken,
	}, nil
}

func collectTokenSecrets(rootObj map[string]any, tokenRoot []string, secrets *secretCollector) {
	objs := []map[string]any{rootObj}
	if len(tokenRoot) > 0 {
		if v, ok := lookupPath(rootObj, tokenRoot); ok {
			if obj, ok := v.(map[string]any); ok {
				objs = append(objs, obj)
			}
		}
	}
	for _, obj := range objs {
		for _, k := range []string{"access_token", "refresh_token"} {
			if s, ok := obj[k].(string); ok && s != "" {
				secrets.addEncoded(1, s)
			}
		}
	}
}

func lookupPath(obj map[string]any, path []string) (any, bool) {
	var cur any = obj
	for _, seg := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, ok := m[seg]
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func matchesStatusValue(got, want any) bool {
	switch w := want.(type) {
	case int64:
		num, ok := got.(json.Number)
		if !ok {
			return false
		}
		// Require exact integer syntax (reject 0.0, 0e0, "0").
		n, err := strconv.ParseInt(num.String(), 10, 64)
		return err == nil && n == w
	case string:
		s, ok := got.(string)
		return ok && s == w
	case bool:
		b, ok := got.(bool)
		return ok && b == w
	default:
		return false
	}
}

func formatStatusValue(v any, secrets []string) string {
	switch x := v.(type) {
	case json.Number:
		return x.String()
	case string:
		return strconv.Quote(excerpt(x, secrets, false))
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return "null"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func extractErrorText(obj map[string]any) string {
	for _, k := range []string{"error_description", "error", "detail"} {
		if s, ok := obj[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func transportError(ctx context.Context, err error, secrets []string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("oauth: %w", ctxErr)
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	detail := excerpt(err.Error(), secrets, false)
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("oauth: %s: %w", detail, context.DeadlineExceeded)
	}
	return fmt.Errorf("oauth: %s", detail)
}

func statusError(resp *http.Response, secrets []string) error {
	message := fmt.Sprintf("oauth: token endpoint returned status %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	if resp.StatusCode >= 200 {
		body, err := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit+1))
		cut := err != nil || len(body) > errorBodyLimit
		if cut {
			body = bytes.TrimRightFunc(body[:min(len(body), errorBodyLimit)], func(r rune) bool {
				return r == utf8.RuneError
			})
		}
		if text := excerpt(string(body), secrets, cut); text != "" {
			message += ": " + text
		}
	}
	return errors.New(message)
}
