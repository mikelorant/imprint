package source

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// DefaultHTTPTimeout bounds a fetch when HTTP.Timeout is not set.
const DefaultHTTPTimeout = 15 * time.Second

const (
	// httpExcerptLimit bounds the server-supplied text quoted in an error.
	httpExcerptLimit = 512
	// httpBodyLimit bounds how much of an error response is read.
	httpBodyLimit = 16 << 10
	// httpMinSecretSegment keeps short path segments such as "api" readable.
	httpMinSecretSegment = 4
)

// HTTP fetches one document over HTTP or HTTPS.
//
// URL, headers, query parameters, form fields, and body values are secrets:
// errors never contain them, and they do not wrap the errors of net/http,
// net/url, or Authorize, which may quote them.
type HTTP struct {
	URL     string
	Method  string            // empty means POST when Form or JSON is set, else GET
	Headers map[string]string // applied to the request before Authorize runs
	Query   map[string]string // merged into URL's query parameters
	Form    map[string]string // encoded as application/x-www-form-urlencoded; exclusive with JSON
	JSON    any               // encoded as application/json; exclusive with Form
	// Timeout bounds the whole exchange. Zero or less means DefaultHTTPTimeout;
	// an earlier context deadline still applies.
	Timeout  time.Duration
	MaxBytes int64 // limit on a 2xx response body; zero means DefaultMaxBytes
	// Authorize optionally modifies the prepared request (for example, to
	// attach OAuth credentials) before it is sent.
	Authorize func(context.Context, *http.Request) error
}

var _ Source = HTTP{}

// Fetch sends the request once and returns the 2xx response body. Redirects are
// not followed and nothing is retried.
func (h HTTP) Fetch(ctx context.Context) ([]byte, error) {
	limit, err := sizeLimit(h.MaxBytes)
	if err != nil {
		return nil, fmt.Errorf("fetch over http: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("fetch over http: %w", err)
	}

	target, err := url.Parse(h.URL)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" {
		return nil, errors.New("fetch over http: URL is not a valid http or https URL")
	}

	hasForm := len(h.Form) > 0
	hasJSON := h.JSON != nil
	if hasForm && hasJSON {
		return nil, errors.New("fetch over http: Form and JSON cannot both be set")
	}

	secrets := newSecretCollector()
	secrets.addURL(h.URL, target)

	if len(h.Query) > 0 {
		query := target.Query()
		for k, v := range h.Query {
			query.Set(k, v)
			secrets.addEncoded(httpMinSecretSegment, v)
		}
		target.RawQuery = query.Encode()
		secrets.addURL(target.String(), target)
	}

	method := h.Method
	if method == "" {
		if hasForm || hasJSON {
			method = http.MethodPost
		} else {
			method = http.MethodGet
		}
	}

	var body io.Reader
	var defaultContentType string
	switch {
	case hasForm:
		values := url.Values{}
		for k, v := range h.Form {
			values.Set(k, v)
			secrets.addEncoded(httpMinSecretSegment, v)
		}
		encoded := values.Encode()
		secrets.add(1, encoded)
		body = strings.NewReader(encoded)
		defaultContentType = "application/x-www-form-urlencoded"
	case hasJSON:
		raw, err := json.Marshal(h.JSON)
		if err != nil {
			return nil, errors.New("fetch over http: cannot encode JSON body")
		}
		secrets.add(1, string(raw))
		secrets.addJSON(raw)
		body = bytes.NewReader(raw)
		defaultContentType = "application/json"
	}

	timeout := h.Timeout
	if timeout <= 0 {
		timeout = DefaultHTTPTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, errors.New("fetch over http: cannot build a request for the URL")
	}
	// Without GetBody the transport cannot send the body a second time.
	req.GetBody = nil

	if defaultContentType != "" {
		req.Header.Set("Content-Type", defaultContentType)
	}
	for k, v := range h.Headers {
		req.Header.Set(k, v)
		secrets.addHeaderValue(v)
	}

	if h.Authorize != nil {
		beforeHeaders := req.Header.Clone()
		beforeURL := req.URL.String()
		if err := h.Authorize(ctx, req); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("fetch over http: %w", ctxErr)
			}
			return nil, errors.New("fetch over http: authorize failed")
		}
		if req.URL != nil && req.URL.String() != beforeURL {
			secrets.addURL(req.URL.String(), req.URL)
		}
		secrets.addChangedHeaders(beforeHeaders, req.Header)
	}

	if err := validateHeaders(req.Header); err != nil {
		return nil, err
	}
	// Clear GetBody again in case Authorize restored it; combined with
	// DisableKeepAlives below this keeps net/http from replaying the request.
	req.GetBody = nil

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	list := secrets.list()
	resp, err := client.Do(req)
	if err != nil {
		return nil, transportError(ctx, err, list)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		data, err := readBounded(ctx, resp.Body, limit)
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				return nil, fmt.Errorf("fetch over http: %w", err)
			}
			return nil, transportError(ctx, err, list)
		}
		return data, nil
	}
	return nil, statusError(resp, list)
}

// transportError describes a failed exchange without wrapping err, whose chain
// holds the URL. Only the context errors stay matchable with errors.Is.
func transportError(ctx context.Context, err error, secrets []string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("fetch over http: %w", ctxErr)
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	detail := excerpt(err.Error(), secrets, false)
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("fetch over http: %s: %w", detail, context.DeadlineExceeded)
	}
	return fmt.Errorf("fetch over http: %s", detail)
}

// statusError describes a non-2xx response. The status text comes from the code
// because the server chooses the reason phrase.
func statusError(resp *http.Response, secrets []string) error {
	message := fmt.Sprintf("fetch over http: status %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	if resp.StatusCode == http.StatusTooManyRequests {
		message = fmt.Sprintf("fetch over http: rate limited (status %d)", resp.StatusCode)
		if after := excerpt(resp.Header.Get("Retry-After"), secrets, false); after != "" {
			message += ", Retry-After: " + after
		}
	}

	// A 101 hands the connection over, out of reach of the deadline, so reading
	// it could block for as long as the server likes.
	if resp.StatusCode >= 200 {
		body, err := io.ReadAll(io.LimitReader(resp.Body, httpBodyLimit+1))
		cut := err != nil || len(body) > httpBodyLimit
		if cut {
			// Part of a rune would hide the partial secret before it.
			body = bytes.TrimRightFunc(body[:min(len(body), httpBodyLimit)], func(r rune) bool {
				return r == utf8.RuneError
			})
		}
		if text := excerpt(string(body), secrets, cut); text != "" {
			message += ": " + text
		}
	}
	return errors.New(message)
}

type secretCollector struct {
	seen   map[string]struct{}
	values []string
}

func newSecretCollector() *secretCollector {
	return &secretCollector{seen: make(map[string]struct{})}
}

func (s *secretCollector) add(minLength int, values ...string) {
	if minLength < 1 {
		minLength = 1
	}
	for _, value := range values {
		if len(value) < minLength {
			continue
		}
		if _, ok := s.seen[value]; ok {
			continue
		}
		s.seen[value] = struct{}{}
		s.values = append(s.values, value)
	}
}

func (s *secretCollector) addEncoded(minLength int, values ...string) {
	for _, value := range values {
		s.add(minLength, value, url.QueryEscape(value), url.PathEscape(value), strings.ReplaceAll(value, "/", `\/`))
		if encoded, err := json.Marshal(value); err == nil && len(encoded) >= 2 {
			escaped := string(encoded[1 : len(encoded)-1])
			s.add(minLength, escaped, strings.ReplaceAll(escaped, "/", `\/`))
		}
	}
}

func (s *secretCollector) addURL(rawURL string, target *url.URL) {
	s.add(1, rawURL)
	if target == nil {
		return
	}
	s.add(1, target.String())
	s.add(2, target.RequestURI(), target.Path, target.EscapedPath())
	segments := append(strings.Split(target.Path, "/"), strings.Split(target.EscapedPath(), "/")...)
	s.add(httpMinSecretSegment, segments...)
	s.add(1, target.RawQuery, target.Fragment)
	for _, values := range target.Query() {
		s.addEncoded(httpMinSecretSegment, values...)
	}
	if target.User != nil {
		password, _ := target.User.Password()
		s.add(1, target.User.String(), password)
		s.addEncoded(httpMinSecretSegment, target.User.Username())
	}
}

func (s *secretCollector) addHeaderValue(value string) {
	s.addEncoded(httpMinSecretSegment, value)
	for _, field := range strings.Fields(value) {
		s.addEncoded(httpMinSecretSegment, field)
	}
}

func (s *secretCollector) addChangedHeaders(before, after http.Header) {
	for name, values := range after {
		if slices.Equal(before.Values(name), values) {
			continue
		}
		for _, value := range values {
			s.addHeaderValue(value)
		}
	}
}

func (s *secretCollector) addJSON(raw []byte) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var parsed any
	if dec.Decode(&parsed) != nil {
		return
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			s.addEncoded(httpMinSecretSegment, x)
		case json.Number:
			s.add(httpMinSecretSegment, x.String())
		case []any:
			for _, elem := range x {
				walk(elem)
			}
		case map[string]any:
			for k, elem := range x {
				s.addEncoded(httpMinSecretSegment, k)
				walk(elem)
			}
		}
	}
	walk(parsed)
}

func validateHeaders(headers http.Header) error {
	for name, values := range headers {
		if !validHeaderName(name) {
			return errors.New("fetch over http: invalid header name")
		}
		for _, value := range values {
			if !validHeaderValue(value) {
				return errors.New("fetch over http: invalid header value")
			}
		}
	}
	return nil
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		if !isTokenChar(name[i]) {
			return false
		}
	}
	return true
}

func isTokenChar(c byte) bool {
	if (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

func validHeaderValue(value string) bool {
	for i := range len(value) {
		c := value[i]
		if (c < ' ' && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

func (s *secretCollector) list() []string {
	slices.SortFunc(s.values, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return s.values
}

// excerpt makes untrusted text fit for an error: one line of printable
// characters, with secrets redacted in any letter case, cut to
// httpExcerptLimit bytes. When cut says text lost its end, a trailing start of
// a secret is dropped too.
func excerpt(text string, secrets []string, cut bool) string {
	text = collapseWhitespace(text)

	normSecrets := normalizeSecrets(secrets)
	if len(normSecrets) > 0 {
		patterns := make([]string, len(normSecrets))
		for i, secret := range normSecrets {
			patterns[i] = regexp.QuoteMeta(secret)
		}
		// Redaction precedes the cut, which could otherwise leave part of a secret.
		text = regexp.MustCompile("(?i)"+strings.Join(patterns, "|")).ReplaceAllLiteralString(text, "[redacted]")
		if cut {
			text = trimPartialSecret(text, normSecrets)
		}
	}

	if len(text) <= httpExcerptLimit {
		return text
	}
	end := httpExcerptLimit
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "..."
}

func collapseWhitespace(s string) string {
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	return strings.Join(strings.Fields(s), " ")
}

func normalizeSecrets(secrets []string) []string {
	seen := make(map[string]struct{}, len(secrets))
	out := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		norm := collapseWhitespace(secret)
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return out
}

// trimPartialSecret drops the longest end of text that begins one of secrets, in
// any letter case. secrets is ordered longest first.
func trimPartialSecret(text string, secrets []string) string {
	for i := range text {
		if len(text)-i > len(secrets[0]) {
			continue
		}
		tail := []rune(text[i:])
		for _, secret := range secrets {
			runes := []rune(secret)
			if len(tail) <= len(runes) && strings.EqualFold(string(tail), string(runes[:len(tail)])) {
				return strings.TrimSpace(text[:i])
			}
		}
	}
	return text
}
