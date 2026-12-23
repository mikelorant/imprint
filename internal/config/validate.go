package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"image/color"
	"io/fs"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// version is the only pipeline.yaml schema version.
const version = 1

// safeAuthName matches a single file name component without leading dots or dashes,
// capped at 64 characters.
var safeAuthName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

var (
	reservedAuthorizeParams = map[string]bool{
		"response_type":         true,
		"client_id":             true,
		"redirect_uri":          true,
		"state":                 true,
		"scope":                 true,
		"code_challenge":        true,
		"code_challenge_method": true,
	}
	reservedTokenParams = map[string]bool{
		"grant_type":    true,
		"code":          true,
		"redirect_uri":  true,
		"refresh_token": true,
		"client_id":     true,
		"client_secret": true,
		"code_verifier": true,
	}
)

// validate checks a Config that has had its defaults applied. It reads no
// files and expands no variables.
func (c Config) validate() error {
	if c.Version != version {
		return fmt.Errorf("version: must be %d, got %d", version, c.Version)
	}
	if c.Name == "" {
		return errors.New("name: required")
	}
	if err := c.Source.validate(); err != nil {
		return fmt.Errorf("source.%w", err)
	}
	if err := c.Transform.validate(); err != nil {
		return fmt.Errorf("transform.%w", err)
	}
	if err := c.Render.validate(); err != nil {
		return fmt.Errorf("render.%w", err)
	}
	if err := c.Encode.validate(); err != nil {
		return fmt.Errorf("encode.%w", err)
	}
	if c.Destination != nil {
		if err := c.Destination.validate(); err != nil {
			return fmt.Errorf("destination.%w", err)
		}
	}
	return nil
}

func (s SourceConfig) validate() error {
	hasPath, hasCommand, hasArgs := s.Path != "", s.Command != "", s.Args != nil
	hasHTTP := s.URL != "" || s.Method != "" || s.Headers != nil || s.Query != nil || s.Form != nil || s.JSON != nil || s.Auth != nil
	switch s.Type {
	case "file":
		if hasCommand || hasArgs {
			return errors.New("type: file takes no command or args")
		}
		if hasHTTP {
			return errors.New("type: file takes no http fields")
		}
		if !hasPath {
			return errors.New("path: required for type file")
		}
		// A path with a variable is only known once expanded; the file source
		// confines it then. One that expands without any, such as "$${x}", is
		// checked now.
		noVariables := func(string) (string, bool) { return "", false }
		if literal, err := ExpandEnv(s.Path, noVariables); err == nil {
			if err := validatePackagePath(literal); err != nil {
				return fmt.Errorf("path: %w", err)
			}
		}
	case "stdin":
		if hasPath || hasCommand || hasArgs {
			return errors.New("type: stdin takes no path, command or args")
		}
		if hasHTTP {
			return errors.New("type: stdin takes no http fields")
		}
	case "exec":
		if hasPath {
			return errors.New("type: exec takes no path")
		}
		if hasHTTP {
			return errors.New("type: exec takes no http fields")
		}
		if !hasCommand {
			return errors.New("command: required for type exec")
		}
	case "http":
		if hasPath || hasCommand || hasArgs {
			return errors.New("type: http takes no path, command or args")
		}
		if s.URL == "" {
			return errors.New("url: required for type http")
		}
		// As for a destination URL, a URL with a variable is checked by ExpandURL.
		noVariables := func(string) (string, bool) { return "", false }
		if literal, err := ExpandEnv(s.URL, noVariables); err == nil {
			if err := validateSourceURL(literal); err != nil {
				return fmt.Errorf("url: %w", err)
			}
		}
		if s.Method != "GET" && s.Method != "POST" {
			return errors.New("method: must be GET or POST")
		}
		if s.Form != nil && s.JSON != nil {
			return errors.New("form and json are mutually exclusive")
		}
		if s.Method == "GET" && (s.Form != nil || s.JSON != nil) {
			return errors.New("method: GET takes no form or json")
		}
		for key, value := range s.Headers {
			if err := validateHeader(key, value, s.Auth != nil); err != nil {
				return fmt.Errorf("headers: %w", err)
			}
		}
		if s.Auth != nil {
			if err := s.Auth.validate(); err != nil {
				return fmt.Errorf("auth.%w", err)
			}
		}
	default:
		// The value is not quoted: it may be a URL under the wrong key.
		return errors.New("type: must be file, stdin, exec or http")
	}
	if err := validateTimeout(s.Timeout); err != nil {
		return err
	}
	if s.MaxBytes != nil && *s.MaxBytes <= 0 {
		return fmt.Errorf("max_bytes: must be positive, got %d", *s.MaxBytes)
	}
	return nil
}

// ExpandURL returns URL with its ${VAR} references expanded by ExpandEnv, which
// must give an https URL, or an http URL to a loopback host. Its errors do not
// repeat the URL.
func (s SourceConfig) ExpandURL(lookup func(string) (string, bool)) (string, error) {
	expanded, err := ExpandEnv(s.URL, lookup)
	if err != nil {
		return "", err
	}
	if err := validateSourceURL(expanded); err != nil {
		return "", err
	}
	return expanded, nil
}

// ExpandHTTP returns a copy of s with its ${VAR} references expanded in URL
// (re-validated as https or loopback http), Headers, Query, Form and string
// leaves in JSON. It does not expand Auth; call Auth.Expand separately. Its
// errors do not repeat secret values.
func (s SourceConfig) ExpandHTTP(lookup func(string) (string, bool)) (SourceConfig, error) {
	out := s
	urlVal, err := s.ExpandURL(lookup)
	if err != nil {
		return SourceConfig{}, fmt.Errorf("source.url: %w", err)
	}
	out.URL = urlVal
	if s.Headers != nil {
		headers := make(map[string]string, len(s.Headers))
		for k, v := range s.Headers {
			expanded, err := ExpandEnv(v, lookup)
			if err != nil {
				return SourceConfig{}, fmt.Errorf("source.headers: %w", err)
			}
			if err := validateHeader(k, expanded, s.Auth != nil); err != nil {
				return SourceConfig{}, fmt.Errorf("source.headers: %w", err)
			}
			headers[k] = expanded
		}
		out.Headers = headers
	}
	if s.Query != nil {
		query, err := expandStringMap(s.Query, lookup)
		if err != nil {
			return SourceConfig{}, fmt.Errorf("source.query: %w", err)
		}
		out.Query = query
	}
	if s.Form != nil {
		form, err := expandStringMap(s.Form, lookup)
		if err != nil {
			return SourceConfig{}, fmt.Errorf("source.form: %w", err)
		}
		out.Form = form
	}
	if s.JSON != nil {
		jsonVal, err := expandJSONValue(s.JSON, lookup)
		if err != nil {
			return SourceConfig{}, fmt.Errorf("source.json: %w", err)
		}
		out.JSON = jsonVal
	}
	return out, nil
}

// Expand returns a copy of a with its ${VAR} references expanded in ClientID,
// ClientSecret, AuthorizeParams and TokenParams only. Static fields
// (AuthorizeURL, TokenURL, RedirectURL, Scope, Name, TokenRoot,
// TokenStatusField, TokenStatusOK, ClientAuth, PKCE) are never expanded.
func (a AuthConfig) Expand(lookup func(string) (string, bool)) (AuthConfig, error) {
	out := a
	clientID, err := ExpandEnv(a.ClientID, lookup)
	if err != nil {
		return AuthConfig{}, fmt.Errorf("source.auth.client_id: %w", err)
	}
	out.ClientID = clientID
	if a.ClientSecret != "" {
		secret, err := ExpandEnv(a.ClientSecret, lookup)
		if err != nil {
			return AuthConfig{}, fmt.Errorf("source.auth.client_secret: %w", err)
		}
		out.ClientSecret = secret
	}
	if out.ClientAuth == "basic" && out.ClientSecret == "" {
		return AuthConfig{}, errors.New("source.auth.client_auth: basic requires client_secret")
	}
	if !out.PKCEEnabled() && out.ClientSecret == "" {
		return AuthConfig{}, errors.New("source.auth.pkce: cannot be false without client_secret")
	}
	if a.AuthorizeParams != nil {
		params, err := expandStringMap(a.AuthorizeParams, lookup)
		if err != nil {
			return AuthConfig{}, fmt.Errorf("source.auth.authorize_params: %w", err)
		}
		out.AuthorizeParams = params
	}
	if a.TokenParams != nil {
		params, err := expandStringMap(a.TokenParams, lookup)
		if err != nil {
			return AuthConfig{}, fmt.Errorf("source.auth.token_params: %w", err)
		}
		out.TokenParams = params
	}
	return out, nil
}

func expandStringMap(in map[string]string, lookup func(string) (string, bool)) (map[string]string, error) {
	out := make(map[string]string, len(in))
	for k, v := range in {
		expanded, err := ExpandEnv(v, lookup)
		if err != nil {
			return nil, err
		}
		out[k] = expanded
	}
	return out, nil
}

func expandJSONValue(v any, lookup func(string) (string, bool)) (any, error) {
	switch val := v.(type) {
	case string:
		return ExpandEnv(val, lookup)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			expanded, err := expandJSONValue(item, lookup)
			if err != nil {
				return nil, err
			}
			out[k] = expanded
		}
		return out, nil
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			expanded, err := expandJSONValue(item, lookup)
			if err != nil {
				return nil, err
			}
			out[i] = expanded
		}
		return out, nil
	default:
		return val, nil
	}
}

func (a AuthConfig) validate() error {
	if a.Type != "oauth2" {
		return errors.New("type: must be oauth2")
	}
	if !safeAuthName.MatchString(a.Name) || strings.Contains(a.Name, "..") || strings.HasSuffix(a.Name, ".") {
		return errors.New("name: must be a safe file name")
	}
	if a.ClientID == "" {
		return errors.New("client_id: required")
	}
	if a.AuthorizeURL == "" {
		return errors.New("authorize_url: required")
	}
	if strings.Contains(a.AuthorizeURL, "${") {
		return errors.New("authorize_url: must not contain variable references")
	}
	if err := validateSourceURL(a.AuthorizeURL); err != nil {
		return fmt.Errorf("authorize_url: %w", err)
	}
	if a.TokenURL == "" {
		return errors.New("token_url: required")
	}
	if strings.Contains(a.TokenURL, "${") {
		return errors.New("token_url: must not contain variable references")
	}
	if err := validateSourceURL(a.TokenURL); err != nil {
		return fmt.Errorf("token_url: %w", err)
	}
	if strings.Contains(a.RedirectURL, "${") {
		return errors.New("redirect_url: must not contain variable references")
	}
	if err := validateRedirectURL(a.RedirectURL); err != nil {
		return fmt.Errorf("redirect_url: %w", err)
	}
	if a.ClientAuth != "basic" && a.ClientAuth != "body" {
		return errors.New("client_auth: must be basic or body")
	}
	if a.ClientAuth == "basic" && a.ClientSecret == "" {
		return errors.New("client_auth: basic requires client_secret")
	}
	if !a.PKCEEnabled() && a.ClientSecret == "" {
		return errors.New("pkce: cannot be false without client_secret")
	}
	if a.TokenRoot != "" {
		if err := validateDotPath(a.TokenRoot); err != nil {
			return fmt.Errorf("token_root: %w", err)
		}
	}
	if a.TokenStatusField != "" {
		if err := validateDotPath(a.TokenStatusField); err != nil {
			return fmt.Errorf("token_status_field: %w", err)
		}
		if a.TokenStatusOK == nil {
			return errors.New("token_status_ok: required with token_status_field")
		}
		switch a.TokenStatusOK.(type) {
		case int64, string, bool:
		default:
			return errors.New("token_status_ok: must be an integer, string or boolean")
		}
	} else if a.TokenStatusOK != nil {
		return errors.New("token_status_ok: requires token_status_field")
	}
	for key := range a.AuthorizeParams {
		if reservedAuthorizeParams[strings.ToLower(key)] {
			return fmt.Errorf("authorize_params: %q is reserved", key)
		}
	}
	for key := range a.TokenParams {
		if reservedTokenParams[strings.ToLower(key)] {
			return fmt.Errorf("token_params: %q is reserved", key)
		}
	}
	return nil
}

func validateDotPath(path string) error {
	for _, seg := range strings.Split(path, ".") {
		if seg == "" {
			return errors.New("must be dot-separated non-empty segments")
		}
	}
	return nil
}

func validateHeader(name, value string, hasAuth bool) error {
	if name == "" {
		return errors.New("name must not be empty")
	}
	if !isHTTPToken(name) {
		return errors.New("name must be a valid HTTP header token")
	}
	if strings.ContainsAny(value, "\r\n\x00") {
		return errors.New("value must not contain CR, LF or NUL")
	}
	switch {
	case strings.EqualFold(name, "Host"),
		strings.EqualFold(name, "Content-Length"),
		strings.EqualFold(name, "Transfer-Encoding"):
		return fmt.Errorf("%s header is forbidden", name)
	case hasAuth && strings.EqualFold(name, "Authorization"):
		return errors.New("Authorization must not be set with auth")
	}
	return nil
}

// isHTTPToken reports whether s matches an RFC 7230 token.
func isHTTPToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		default:
			return false
		}
	}
	return true
}

func (t TransformConfig) validate() error {
	hasFile, hasExpr := t.File != "", t.Expr != ""
	switch t.Type {
	case "identity":
		if hasFile || hasExpr {
			return errors.New("type: identity takes no file or expr")
		}
	case "text":
		if hasFile || hasExpr {
			return errors.New("type: text takes no file or expr")
		}
	case "jq":
		if hasFile == hasExpr {
			return errors.New("type: jq needs exactly one of file or expr")
		}
		if hasFile {
			if err := validatePackagePath(t.File); err != nil {
				return fmt.Errorf("file: %w", err)
			}
		}
	default:
		return fmt.Errorf("type: must be identity, text or jq, got %q", t.Type)
	}
	return validateTimeout(t.Timeout)
}

func (r RenderConfig) validate() error {
	if r.Type != "html" {
		return fmt.Errorf("type: must be html, got %q", r.Type)
	}
	if r.Backend != "webengine" {
		return fmt.Errorf("backend: must be webengine, got %q", r.Backend)
	}
	if err := validatePackagePath(r.Template); err != nil {
		return fmt.Errorf("template: %w", err)
	}
	if r.Width <= 0 {
		return fmt.Errorf("width: must be positive, got %d", r.Width)
	}
	if r.Height <= 0 {
		return fmt.Errorf("height: must be positive, got %d", r.Height)
	}
	return validateTimeout(r.Timeout)
}

func (e EncodeConfig) validate() error {
	if e.Format != "png" {
		return fmt.Errorf("format: must be png, got %q", e.Format)
	}
	if e.BitDepth != nil && *e.BitDepth != defaultBitDepth {
		return fmt.Errorf("bit_depth: must be %d, got %d", defaultBitDepth, *e.BitDepth)
	}
	if _, err := e.GreyPalette(); err != nil {
		return fmt.Errorf("palette: %w", err)
	}
	if e.Dithering != defaultDithering {
		return fmt.Errorf("dithering: must be %s, got %q", defaultDithering, e.Dithering)
	}
	if e.Overflow != defaultOverflow {
		return fmt.Errorf("overflow: must be %s, got %q", defaultOverflow, e.Overflow)
	}
	return nil
}

// GreyPalette returns the four palette entries in their configured order. They
// must be different grey #RRGGBB shades.
func (e EncodeConfig) GreyPalette() ([4]color.Gray, error) {
	var palette [4]color.Gray
	if len(e.Palette) != len(palette) {
		return [4]color.Gray{}, fmt.Errorf("needs %d shades, got %d", len(palette), len(e.Palette))
	}
	seen := make(map[uint8]bool, len(palette))
	for i, entry := range e.Palette {
		digits, hasHash := strings.CutPrefix(entry, "#")
		rgb, err := hex.DecodeString(digits)
		if !hasHash || err != nil || len(rgb) != 3 {
			return [4]color.Gray{}, fmt.Errorf("%q is not a #RRGGBB colour", entry)
		}
		if rgb[0] != rgb[1] || rgb[1] != rgb[2] {
			return [4]color.Gray{}, fmt.Errorf("%q is not grey", entry)
		}
		if seen[rgb[0]] {
			return [4]color.Gray{}, fmt.Errorf("%q repeats a shade", entry)
		}
		seen[rgb[0]] = true
		palette[i] = color.Gray{Y: rgb[0]}
	}
	return palette, nil
}

func (d DestinationConfig) validate() error {
	hasPath, hasURL, hasTimeout := d.Path != "", d.URL != "", d.Timeout != nil
	switch d.Type {
	case "file":
		if hasURL || hasTimeout {
			return errors.New("type: file takes no url or timeout")
		}
		if !hasPath {
			return errors.New("path: required for type file")
		}
	case "stdout":
		if hasPath || hasURL || hasTimeout {
			return errors.New("type: stdout takes no path, url or timeout")
		}
	case "http":
		if hasPath {
			return errors.New("type: http takes no path")
		}
		if !hasURL {
			return errors.New("url: required for type http")
		}
		// As for a source path, a URL with a variable is checked by ExpandURL.
		noVariables := func(string) (string, bool) { return "", false }
		if literal, err := ExpandEnv(d.URL, noVariables); err == nil {
			if err := validateURL(literal); err != nil {
				return fmt.Errorf("url: %w", err)
			}
		}
	default:
		// The value is not quoted: it may be the URL under the wrong key.
		return errors.New("type: must be file, stdout or http")
	}
	return validateTimeout(d.Timeout)
}

// ExpandURL returns URL with its ${VAR} references expanded by ExpandEnv, which
// must give an http or https URL with a host. Its errors do not repeat the URL.
func (d DestinationConfig) ExpandURL(lookup func(string) (string, bool)) (string, error) {
	expanded, err := ExpandEnv(d.URL, lookup)
	if err != nil {
		return "", err
	}
	if err := validateURL(expanded); err != nil {
		return "", err
	}
	return expanded, nil
}

// validateURL accepts an http or https URL with a host, no whitespace and, if it
// has a port, one from 1 to 65535. The URL is a secret, so the error neither
// quotes it nor wraps url.Parse's error, which does.
func validateURL(raw string) error {
	invalid := errors.New("must be an http or https URL with a host, a valid port and no whitespace")
	if _, err := parseValidatedURL(raw); err != nil {
		return invalid
	}
	return nil
}

// validateSourceURL accepts an https URL, or an http URL to a loopback host.
// Like validateURL, its error never repeats the URL.
func validateSourceURL(raw string) error {
	invalid := errors.New("must be an https URL, or an http URL to a loopback host, with a valid port and no whitespace")
	parsed, err := parseValidatedURL(raw)
	if err != nil {
		return invalid
	}
	if parsed.Scheme == "http" && !isLoopbackHost(parsed.Hostname()) {
		return invalid
	}
	return nil
}

// validateRedirectURL accepts only an http URL to a loopback host with an
// explicit port. Like validateURL, its error never repeats the URL.
func validateRedirectURL(raw string) error {
	invalid := errors.New("must be an http URL to a loopback host, with an explicit port and no whitespace")
	parsed, err := parseValidatedURL(raw)
	if err != nil {
		return invalid
	}
	if parsed.Scheme != "http" || !isLoopbackHost(parsed.Hostname()) || parsed.Port() == "" {
		return invalid
	}
	return nil
}

func parseValidatedURL(raw string) (*url.URL, error) {
	// url.Parse allows spaces after the host, which would become part of a secret
	// path or query. Reject control characters, backslashes and fragments too.
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return nil, errors.New("invalid URL")
	}
	if strings.ContainsAny(raw, `\#`) {
		return nil, errors.New("invalid URL")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Opaque != "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, errors.New("invalid URL")
	}
	host := parsed.Hostname()
	if host == "" || strings.HasSuffix(host, ".") {
		return nil, errors.New("invalid URL")
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 || strconv.FormatUint(number, 10) != port {
			return nil, errors.New("invalid URL")
		}
	}
	return parsed, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback() && addr.Zone() == "" && !addr.Is4In6()
}

// validatePackagePath accepts a slash-separated path to a file that stays inside
// the package. Symlinks are confined by os.Root when the file is opened.
func validatePackagePath(path string) error {
	switch path {
	case "":
		return errors.New("required")
	case ".":
		return errors.New(`"." is the package directory, not a file`)
	}
	if !fs.ValidPath(path) || strings.Contains(path, `\`) {
		return fmt.Errorf("%q is not a relative path inside the package", path)
	}
	return nil
}

func validateTimeout(timeout *Duration) error {
	if timeout != nil && timeout.Duration <= 0 {
		return fmt.Errorf("timeout: must be positive, got %s", timeout.Duration)
	}
	return nil
}
