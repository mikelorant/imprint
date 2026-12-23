package destination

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

	"github.com/mikelorant/imprint/internal/encode"
)

// DefaultHTTPTimeout bounds a delivery when HTTP.Timeout is not set.
const DefaultHTTPTimeout = 30 * time.Second

const (
	// httpExcerptLimit bounds the server-supplied text quoted in an error.
	httpExcerptLimit = 512
	// httpBodyLimit bounds how much of an error response is read.
	httpBodyLimit = 16 << 10
	// httpMinSecretSegment keeps short path segments such as "api" readable.
	httpMinSecretSegment = 4
)

// httpPublicSegments are the fixed route words of a plugin image URL, which
// stay readable on their own. Any other long enough segment is secret.
var httpPublicSegments = []string{"plugin_settings", "image"}

// HTTP posts artifacts to URL as the raw request body.
//
// URL is a secret: errors never contain it, and they do not wrap the errors of
// net/http or net/url, which quote it.
type HTTP struct {
	URL string
	// Timeout bounds the whole exchange. Zero or less means DefaultHTTPTimeout;
	// an earlier context deadline still applies.
	Timeout time.Duration
}

// Deliver posts the artifact once, with its MIME type as the Content-Type. Any
// 2xx response is success. Redirects are not followed and nothing is retried.
func (h HTTP) Deliver(ctx context.Context, artifact encode.Artifact) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("deliver over http: %w", err)
	}

	target, err := url.Parse(h.URL)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" {
		return errors.New("deliver over http: URL is not a valid http or https URL")
	}

	timeout := h.Timeout
	if timeout <= 0 {
		timeout = DefaultHTTPTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(artifact.Bytes))
	if err != nil {
		return errors.New("deliver over http: cannot build a request for the URL")
	}
	// Without GetBody the transport cannot send the body a second time.
	req.GetBody = nil
	req.Header.Set("Content-Type", artifact.MIME)

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	secrets := urlSecrets(h.URL, target)
	resp, err := client.Do(req)
	if err != nil {
		return transportError(ctx, err, secrets)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return statusError(resp, secrets)
}

// transportError describes a failed exchange without wrapping err, whose chain
// holds the URL. Only the context errors stay matchable with errors.Is.
func transportError(ctx context.Context, err error, secrets []string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("deliver over http: %w", ctxErr)
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	detail := excerpt(err.Error(), secrets, false)
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("deliver over http: %s: %w", detail, context.DeadlineExceeded)
	}
	return fmt.Errorf("deliver over http: %s", detail)
}

// statusError describes a non-2xx response. The status text comes from the code
// because the server chooses the reason phrase.
func statusError(resp *http.Response, secrets []string) error {
	message := fmt.Sprintf("deliver over http: status %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	if resp.StatusCode == http.StatusTooManyRequests {
		message = fmt.Sprintf("deliver over http: rate limited (status %d)", resp.StatusCode)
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

// urlSecrets lists the forms of the URL and its parts that a server or an error
// might repeat, longest first. It always holds at least rawURL.
func urlSecrets(rawURL string, target *url.URL) []string {
	seen := make(map[string]struct{})
	var secrets []string
	add := func(minLength int, values ...string) {
		if minLength < 1 {
			minLength = 1
		}
		for _, value := range values {
			if len(value) < minLength {
				continue
			}
			if _, ok := seen[value]; ok {
				continue
			}
			seen[value] = struct{}{}
			secrets = append(secrets, value)
		}
	}
	addEncoded := func(minLength int, values ...string) {
		for _, value := range values {
			add(minLength, value, url.QueryEscape(value), url.PathEscape(value), strings.ReplaceAll(value, "/", `\/`))
			if encoded, err := json.Marshal(value); err == nil && len(encoded) >= 2 {
				escaped := string(encoded[1 : len(encoded)-1])
				add(minLength, escaped, strings.ReplaceAll(escaped, "/", `\/`))
			}
		}
	}
	addEncoded(1, rawURL, target.String())
	addEncoded(2, target.RequestURI(), target.Path, target.EscapedPath())
	segments := append(strings.Split(target.Path, "/"), strings.Split(target.EscapedPath(), "/")...)
	addEncoded(httpMinSecretSegment, slices.DeleteFunc(segments, func(segment string) bool {
		return slices.Contains(httpPublicSegments, segment)
	})...)
	addEncoded(1, target.RawQuery, target.Fragment)
	for _, values := range target.Query() {
		addEncoded(httpMinSecretSegment, values...)
	}
	if target.User != nil {
		password, _ := target.User.Password()
		addEncoded(1, target.User.String(), password)
		addEncoded(httpMinSecretSegment, target.User.Username())
	}
	slices.SortFunc(secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return secrets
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
