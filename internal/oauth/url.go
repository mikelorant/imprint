// Package oauth implements a generic OAuth 2.0 client with interactive login,
// PKCE S256 support, refresh-before-use, and origin-pinned token storage.
package oauth

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// CanonicalOrigin validates rawURL and returns its canonical origin
// "scheme://host[:port]" with default ports (80 for http, 443 for https)
// omitted, matching tokenstore.NormalizeOrigin.
//
// HTTPS is required everywhere except strict loopback addresses (IPv4/IPv6
// loopback parsed via netip.ParseAddr, or exact ASCII "localhost").
// Whitespace, control characters, backslashes, userinfo, opaque URLs,
// fragments, trailing dots on hostnames, and non-canonical ports are rejected.
func CanonicalOrigin(rawURL string) (string, error) {
	u, err := parseStrictURL(rawURL, false)
	if err != nil {
		return "", err
	}
	return formatOrigin(u), nil
}

// CanonicalTokenURL validates rawURL under the same rules as CanonicalOrigin
// and returns the canonical "scheme://host[:port]<escaped_path>[?<raw_query>]".
func CanonicalTokenURL(rawURL string) (string, error) {
	u, err := parseStrictURL(rawURL, false)
	if err != nil {
		return "", err
	}
	return formatCanonicalURL(u), nil
}

// CanonicalRedirectURL validates an OAuth 2.0 redirect_uri. It must be either
// an https URL with a valid host, or a strict loopback http URL with an
// explicit port in 1..65535.
func CanonicalRedirectURL(rawURL string) (string, error) {
	u, err := parseStrictURL(rawURL, true)
	if err != nil {
		return "", err
	}
	return formatCanonicalURL(u), nil
}

func parseStrictURL(rawURL string, requireLoopbackPort bool) (*url.URL, error) {
	if rawURL == "" {
		return nil, errors.New("URL is empty")
	}
	for i := 0; i < len(rawURL); i++ {
		b := rawURL[i]
		if b <= 0x20 || b == 0x7f {
			return nil, errors.New("URL must not contain whitespace or control characters")
		}
		if b == '\\' {
			return nil, errors.New("URL must not contain backslashes")
		}
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("URL could not be parsed")
	}
	if u.Opaque != "" {
		return nil, errors.New("URL must not be opaque")
	}
	if u.User != nil {
		return nil, errors.New("URL must not include userinfo")
	}
	if u.Fragment != "" || strings.Contains(rawURL, "#") {
		return nil, errors.New("URL must not include a fragment")
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("URL scheme must be http or https")
	}

	host := u.Hostname()
	if host == "" {
		return nil, errors.New("URL host is empty")
	}
	if strings.HasSuffix(host, ".") {
		return nil, errors.New("URL host must not have a trailing dot")
	}

	// Reject ambiguous numeric IPv4 encodings (decimal, hex, octal) and
	// IPv4-mapped IPv6 addresses like ::ffff:127.0.0.1.
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return nil, errors.New("URL host must not include an IPv6 zone")
		}
		if addr.Is4In6() {
			return nil, errors.New("URL host must not be an IPv4-mapped IPv6 address")
		}
		if scheme == "http" && !addr.IsLoopback() {
			return nil, errors.New("http URL is allowed only for loopback addresses")
		}
	} else {
		lowerHost := strings.ToLower(host)
		if scheme == "http" && lowerHost != "localhost" {
			return nil, errors.New("http URL is allowed only for loopback addresses")
		}
		if isNumericOrAmbiguousIPv4(lowerHost) {
			return nil, errors.New("URL host must not use non-canonical IPv4 notation")
		}
	}

	port := u.Port()
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
			return nil, errors.New("URL port is not canonical")
		}
	} else if requireLoopbackPort && scheme == "http" {
		return nil, errors.New("loopback http redirect URL must include an explicit port")
	}

	u.Scheme = scheme
	u.Host = formatHostPort(strings.ToLower(host), scheme, port)
	return u, nil
}

func isNumericOrAmbiguousIPv4(host string) bool {
	if host == "" {
		return false
	}
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		// Decimal or octal label.
		allDigits := true
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			continue
		}
		// Hex label (0x...).
		if len(p) > 2 && p[0] == '0' && p[1] == 'x' {
			allHex := true
			for i := 2; i < len(p); i++ {
				c := p[i]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
					allHex = false
					break
				}
			}
			if allHex {
				continue
			}
		}
		return false
	}
	return true
}

func isLoopbackHTTPURL(u *url.URL) bool {
	if u == nil || strings.ToLower(u.Scheme) != "http" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback() && !addr.Is4In6() && addr.Zone() == ""
}

func formatOrigin(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + u.Host
}

func formatCanonicalURL(u *url.URL) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(u.Scheme))
	b.WriteString("://")
	b.WriteString(u.Host)
	b.WriteString(u.EscapedPath())
	if u.RawQuery != "" {
		b.WriteByte('?')
		b.WriteString(u.RawQuery)
	}
	return b.String()
}

func formatHostPort(lowerHost, scheme, port string) string {
	isDefault := port == "" || (scheme == "http" && port == "80") || (scheme == "https" && port == "443")
	if isDefault {
		if strings.Contains(lowerHost, ":") {
			return "[" + lowerHost + "]"
		}
		return lowerHost
	}
	if strings.Contains(lowerHost, ":") {
		return "[" + lowerHost + "]:" + port
	}
	return lowerHost + ":" + port
}
