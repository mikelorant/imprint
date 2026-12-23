package oauth

import "testing"

func TestCanonicalOrigin(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "https default port omitted", input: "https://WBSAPI.Withings.NET:443/measure?a=1", want: "https://wbsapi.withings.net"},
		{name: "https no port", input: "https://api.example.com/v1/data", want: "https://api.example.com"},
		{name: "https non-default port", input: "https://api.example.com:8443/v1", want: "https://api.example.com:8443"},
		{name: "http loopback ipv4", input: "http://127.0.0.1:9876/callback", want: "http://127.0.0.1:9876"},
		{name: "http loopback default port omitted", input: "http://127.0.0.1:80/x", want: "http://127.0.0.1"},
		{name: "http localhost", input: "HTTP://LocalHost:9876/cb", want: "http://localhost:9876"},
		{name: "http loopback ipv6", input: "http://[::1]:9876/callback", want: "http://[::1]:9876"},
		{name: "empty", input: "", wantErr: true},
		{name: "non-loopback http", input: "http://api.example.com/measure", wantErr: true},
		{name: "ftp scheme", input: "ftp://example.com/file", wantErr: true},
		{name: "userinfo", input: "https://user:pass@example.com/", wantErr: true},
		{name: "empty userinfo", input: "https://@example.com/", wantErr: true},
		{name: "backslash", input: `https://good.com\@evil.com/`, wantErr: true},
		{name: "fragment", input: "https://example.com/a#frag", wantErr: true},
		{name: "empty fragment", input: "https://example.com/a#", wantErr: true},
		{name: "space", input: "https://example.com/ a", wantErr: true},
		{name: "newline", input: "https://example.com/\n", wantErr: true},
		{name: "trailing dot", input: "https://example.com./a", wantErr: true},
		{name: "port zero", input: "https://example.com:0/a", wantErr: true},
		{name: "port leading zero", input: "https://example.com:0443/a", wantErr: true},
		{name: "port overflow", input: "https://example.com:99999/a", wantErr: true},
		{name: "ipv4-mapped ipv6 loopback", input: "http://[::ffff:127.0.0.1]:9876/cb", wantErr: true},
		{name: "unspecified ipv4", input: "http://0.0.0.0:9876/cb", wantErr: true},
		{name: "decimal ipv4", input: "http://2130706433:9876/cb", wantErr: true},
		{name: "octal ipv4", input: "http://0177.0.0.1:9876/cb", wantErr: true},
		{name: "hex ipv4", input: "http://0x7f.0.0.1:9876/cb", wantErr: true},
		{name: "opaque url", input: "https:opaque", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CanonicalOrigin(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("CanonicalOrigin(%q) = %q, want error", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("CanonicalOrigin(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("CanonicalOrigin(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestCanonicalTokenURL(t *testing.T) {
	got, err := CanonicalTokenURL("HTTPS://WBSAPI.Withings.NET:443/v2/oauth2?foo=bar")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "https://wbsapi.withings.net/v2/oauth2?foo=bar"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	if _, err := CanonicalTokenURL("http://example.com/oauth2/token"); err == nil {
		t.Fatal("expected non-loopback http token URL to be rejected")
	}
}

func TestCanonicalRedirectURL(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "loopback with port", input: "http://127.0.0.1:9876/callback", want: "http://127.0.0.1:9876/callback"},
		{name: "loopback without port", input: "http://127.0.0.1/callback", wantErr: true},
		{name: "localhost without port", input: "http://localhost/callback", wantErr: true},
		{name: "https without port", input: "https://example.com/callback", want: "https://example.com/callback"},
		{name: "non-loopback http", input: "http://example.com:9876/callback", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CanonicalRedirectURL(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("CanonicalRedirectURL(%q) = %q, want error", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("CanonicalRedirectURL(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("CanonicalRedirectURL(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
