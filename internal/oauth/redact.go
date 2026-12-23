package oauth

import (
	"cmp"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// excerptLimit bounds server-supplied text quoted in an error.
	excerptLimit = 512
	// errorBodyLimit bounds how much of a token endpoint response body is read on error.
	errorBodyLimit = 16 << 10
	// responseBodyLimit bounds how much of a token endpoint response body is read on success.
	responseBodyLimit = 1 << 20
	// minSecretSegment keeps short words readable when scrubbing.
	minSecretSegment = 4
)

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
		s.add(minLength, value, url.QueryEscape(value), url.PathEscape(value))
	}
}

func (s *secretCollector) addURL(rawURL string) {
	s.add(1, rawURL)
	u, err := url.Parse(rawURL)
	if err != nil {
		return
	}
	s.add(1, u.String())
	if u.RawQuery != "" {
		s.add(1, u.RawQuery)
	}
	for _, values := range u.Query() {
		s.addEncoded(minSecretSegment, values...)
	}
	if u.User != nil {
		password, _ := u.User.Password()
		s.add(1, u.User.String(), password)
		s.addEncoded(minSecretSegment, u.User.Username())
	}
}

func (s *secretCollector) list() []string {
	slices.SortFunc(s.values, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return s.values
}

// excerpt makes untrusted text safe for errors: one line of printable
// characters, with secrets redacted in any letter case, cut to excerptLimit
// bytes. When cut is true, a trailing prefix of any secret is dropped too.
func excerpt(text string, secrets []string, cut bool) string {
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, "?"))
	text = strings.Join(strings.Fields(text), " ")

	if len(secrets) > 0 {
		patterns := make([]string, len(secrets))
		for i, secret := range secrets {
			patterns[i] = regexp.QuoteMeta(strings.ToValidUTF8(secret, "?"))
		}
		text = regexp.MustCompile("(?i)"+strings.Join(patterns, "|")).ReplaceAllLiteralString(text, "[redacted]")
		if cut {
			text = trimPartialSecret(text, secrets)
		}
	}

	if len(text) <= excerptLimit {
		return text
	}
	end := excerptLimit
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "..."
}

// trimPartialSecret drops the longest suffix of text that begins one of
// secrets, in any letter case. secrets must be sorted longest first.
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
