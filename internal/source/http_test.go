package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
)

const (
	httpSecretID     = "s3cret-source-id"
	httpSecretPath   = "/api/private/" + httpSecretID
	httpSecretHeader = "hdr-s3cret-token-99"
	httpSecretQuery  = "qry-s3cret-value-88"
	httpSecretForm   = "frm-s3cret-value-77"
	httpSecretJSON   = "jsn-s3cret-value-66"
	httpSecretAuth   = "oauth-s3cret-bearer-55"
)

func newHTTPSource(t *testing.T, handler http.HandlerFunc) HTTP {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return HTTP{URL: server.URL + httpSecretPath}
}

func requireNoHTTPSecret(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("Fetch succeeded, want an error")
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		t.Errorf("error chain holds a *url.Error: %v", err)
	}
	needles := []string{
		"s3cret",
		"private",
		httpSecretID,
		httpSecretHeader,
		httpSecretQuery,
		httpSecretForm,
		httpSecretJSON,
		httpSecretAuth,
	}
	for text := err; text != nil; text = errors.Unwrap(text) {
		lower := strings.ToLower(text.Error())
		for _, needle := range needles {
			if strings.Contains(lower, strings.ToLower(needle)) {
				t.Errorf("error reveals secret %q: %v", needle, text)
			}
		}
	}
}

func TestHTTPFetchDefaultGETWithHeadersAndQuery(t *testing.T) {
	var requests atomic.Int32
	src := newHTTPSource(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		if r.URL.Path != httpSecretPath {
			t.Errorf("path = %q, want %q", r.URL.Path, httpSecretPath)
		}
		if got := r.Header.Get("X-API-Key"); got != httpSecretHeader {
			t.Errorf("X-API-Key = %q, want %q", got, httpSecretHeader)
		}
		if got := r.URL.Query().Get("token"); got != httpSecretQuery {
			t.Errorf("query token = %q, want %q", got, httpSecretQuery)
		}
		if got := r.URL.Query().Get("existing"); got != "keep" {
			t.Errorf("query existing = %q, want keep", got)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "hello world")
	})
	src.URL += "?existing=keep"
	src.Headers = map[string]string{"X-API-Key": httpSecretHeader}
	src.Query = map[string]string{"token": httpSecretQuery}

	got, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if string(got) != "hello world" {
		t.Errorf("body = %q, want %q", got, "hello world")
	}
	if requests.Load() != 1 {
		t.Errorf("requests = %d, want 1", requests.Load())
	}
}

func TestHTTPFetchFormDefaultsToPOST(t *testing.T) {
	src := newHTTPSource(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want POST", r.Method)
		}
		if got := r.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
			t.Errorf("Content-Type = %q, want application/x-www-form-urlencoded", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		values, err := url.ParseQuery(string(body))
		if err != nil {
			t.Errorf("parse form: %v", err)
		}
		if got := values.Get("secret"); got != httpSecretForm {
			t.Errorf("form secret = %q, want %q", got, httpSecretForm)
		}
		_, _ = io.WriteString(w, "form-ok")
	})
	src.Form = map[string]string{"secret": httpSecretForm}

	got, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if string(got) != "form-ok" {
		t.Errorf("body = %q, want form-ok", got)
	}
}

func TestHTTPFetchJSONDefaultsToPOSTAndAllowsCustomMethod(t *testing.T) {
	for _, method := range []string{"", http.MethodPut} {
		wantMethod := method
		if wantMethod == "" {
			wantMethod = http.MethodPost
		}
		src := newHTTPSource(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != wantMethod {
				t.Errorf("method = %q, want %q", r.Method, wantMethod)
			}
			if got := r.Header.Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", got)
			}
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode json: %v", err)
			}
			if payload["secret"] != httpSecretJSON {
				t.Errorf("json secret = %v, want %q", payload["secret"], httpSecretJSON)
			}
			_, _ = io.WriteString(w, "json-ok")
		})
		src.Method = method
		src.JSON = map[string]any{"secret": httpSecretJSON}

		got, err := src.Fetch(context.Background())
		if err != nil {
			t.Fatalf("method %q: Fetch: %v", method, err)
		}
		if string(got) != "json-ok" {
			t.Errorf("method %q: body = %q, want json-ok", method, got)
		}
	}
}

func TestHTTPFetchRejectsFormAndJSONTogether(t *testing.T) {
	src := HTTP{
		URL:  "http://127.0.0.1:1" + httpSecretPath,
		Form: map[string]string{"secret": httpSecretForm},
		JSON: map[string]string{"secret": httpSecretJSON},
	}
	err := func() error { _, err := src.Fetch(context.Background()); return err }()
	requireNoHTTPSecret(t, err)
	if want := "fetch over http: Form and JSON cannot both be set"; err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

func TestHTTPFetchRejectsUnencodableJSON(t *testing.T) {
	src := HTTP{
		URL:  "http://127.0.0.1:1" + httpSecretPath,
		JSON: make(chan int),
	}
	_, err := src.Fetch(context.Background())
	requireNoHTTPSecret(t, err)
	if want := "fetch over http: cannot encode JSON body"; err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

func TestHTTPFetchAcceptsAny2xx(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusNoContent, 299} {
		src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		})
		if _, err := src.Fetch(context.Background()); err != nil {
			t.Errorf("status %d: %v", status, err)
		}
	}
}

func TestHTTPFetchRespectsMaxBytes(t *testing.T) {
	src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "123456")
	})
	src.MaxBytes = 5

	_, err := src.Fetch(context.Background())
	requireNoHTTPSecret(t, err)
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("error = %v, want ErrTooLarge", err)
	}

	src.MaxBytes = -1
	_, err = src.Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "negative size limit") {
		t.Errorf("error = %v, want negative size limit", err)
	}
}

func TestHTTPFetchAuthorizeHookAndRedaction(t *testing.T) {
	var called atomic.Bool
	src := newHTTPSource(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+httpSecretAuth {
			t.Errorf("Authorization = %q", got)
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "bad token Bearer "+httpSecretAuth+" for "+r.URL.Path)
	})
	src.Authorize = func(_ context.Context, req *http.Request) error {
		called.Store(true)
		req.Header.Set("Authorization", "Bearer "+httpSecretAuth)
		return nil
	}

	_, err := src.Fetch(context.Background())
	if !called.Load() {
		t.Fatal("Authorize was not called")
	}
	requireNoHTTPSecret(t, err)

	// Errors returned by Authorize must also hide secrets and not wrap *url.Error.
	src.Authorize = func(_ context.Context, req *http.Request) error {
		return &url.Error{Op: "Get", URL: req.URL.String(), Err: errors.New("denied " + httpSecretAuth)}
	}
	_, err = src.Fetch(context.Background())
	requireNoHTTPSecret(t, err)
}

func TestHTTPFetchReportsStatusAndBodyOnce(t *testing.T) {
	for _, status := range []int{http.StatusUnprocessableEntity, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		var requests atomic.Int32
		src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			http.Error(w, "upstream failed", status)
		})

		_, err := src.Fetch(context.Background())
		requireNoHTTPSecret(t, err)
		want := fmt.Sprintf("fetch over http: status %d %s: upstream failed", status, http.StatusText(status))
		if err.Error() != want {
			t.Errorf("error = %q, want %q", err, want)
		}
		if got := requests.Load(); got != 1 {
			t.Errorf("status %d: requests = %d, want 1", status, got)
		}
	}
}

func TestHTTPFetchReportsRateLimit(t *testing.T) {
	for retryAfter, want := range map[string]string{
		"120": "fetch over http: rate limited (status 429), Retry-After: 120: slow down",
		"":    "fetch over http: rate limited (status 429): slow down",
	} {
		src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "slow down\n")
		})

		_, err := src.Fetch(context.Background())
		requireNoHTTPSecret(t, err)
		if err.Error() != want {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
}

func TestHTTPFetchDoesNotFollowRedirects(t *testing.T) {
	var followed atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		followed.Add(1)
	}))
	t.Cleanup(other.Close)

	for _, status := range []int{
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		src := newHTTPSource(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+r.URL.Path, status)
		})

		_, err := src.Fetch(context.Background())
		requireNoHTTPSecret(t, err)
		if !strings.Contains(err.Error(), "status "+strconv.Itoa(status)) {
			t.Errorf("error = %q, want status %d", err, status)
		}
	}
	if got := followed.Load(); got != 0 {
		t.Errorf("followed %d redirects", got)
	}
}

func TestHTTPFetchRedactsAllSecretEchoes(t *testing.T) {
	for name, echo := range map[string]func(r *http.Request) string{
		"full URL":     func(r *http.Request) string { return "http://" + r.Host + r.URL.RequestURI() },
		"path":         func(r *http.Request) string { return r.URL.Path },
		"id":           func(*http.Request) string { return "missing " + httpSecretID },
		"upper case":   func(*http.Request) string { return strings.ToUpper(httpSecretPath) },
		"JSON escaped": func(*http.Request) string { return strings.ReplaceAll(httpSecretPath, "/", `\/`) },
		"URL encoded":  func(*http.Request) string { return url.QueryEscape(httpSecretPath) },
		"header":       func(*http.Request) string { return "bad header " + httpSecretHeader },
		"query":        func(*http.Request) string { return "bad query " + httpSecretQuery },
		"form":         func(*http.Request) string { return "bad form " + httpSecretForm },
		"across the excerpt limit": func(*http.Request) string {
			return strings.Repeat("x", httpExcerptLimit-4) + httpSecretID
		},
		"across the read limit": func(*http.Request) string {
			return strings.Repeat("\n", httpBodyLimit-8) + httpSecretID
		},
	} {
		t.Run(name, func(t *testing.T) {
			src := newHTTPSource(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", echo(r))
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, echo(r))
			})
			src.Headers = map[string]string{"X-API-Key": httpSecretHeader}
			src.Query = map[string]string{"q": httpSecretQuery}
			src.Form = map[string]string{"f": httpSecretForm}

			_, err := src.Fetch(context.Background())
			requireNoHTTPSecret(t, err)
		})
	}
}

func TestHTTPFetchRedactsJSONBodyEcho(t *testing.T) {
	src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "invalid payload value "+strings.ToUpper(httpSecretJSON))
	})
	src.JSON = map[string]any{"nested": map[string]any{"secret": httpSecretJSON}}

	_, err := src.Fetch(context.Background())
	requireNoHTTPSecret(t, err)
}

func TestHTTPFetchHidesSecretInCutBody(t *testing.T) {
	padding := func(room int) string { return strings.Repeat("\n", httpBodyLimit-room) }
	tail := strings.Repeat("\n", 100)
	const keep, marker = 8, "{url length}"
	for name, test := range map[string]struct {
		body    string
		dropped bool
		want    string
	}{
		"oversize, secret before the limit": {
			body: marker + httpSecretID + tail,
			want: ": [redacted]",
		},
		"oversize, secret across the limit": {
			body: padding(len(httpSecretID)-1) + httpSecretID + tail,
		},
		"oversize, rune across the limit": {
			body: padding(len("s3cr")+1) + "s3cr\u00e9" + tail,
		},
		"dropped, whole secret": {
			body:    "unknown source " + httpSecretID + marker,
			dropped: true,
			want:    ": unknown source [redacted]",
		},
		"dropped, part of the secret": {
			body:    "unknown source " + strings.ToUpper(httpSecretID[:9]),
			dropped: true,
			want:    ": unknown source",
		},
		"dropped, part of the path": {
			body:    "no route " + httpSecretPath[:len(httpSecretPath)-2],
			dropped: true,
			want:    ": no route /api/[redacted]/",
		},
	} {
		t.Run(name, func(t *testing.T) {
			src := newHTTPSource(t, func(w http.ResponseWriter, r *http.Request) {
				urlLength := len("http://" + r.Host + r.URL.Path)
				fill := padding(urlLength + keep)
				if test.dropped {
					fill = strings.Repeat("\n", urlLength-keep)
				}
				body := strings.Replace(test.body, marker, fill, 1)
				if test.dropped {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)+500))
				}
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, body)
			})

			_, err := src.Fetch(context.Background())
			requireNoHTTPSecret(t, err)
			if want := "fetch over http: status 422 Unprocessable Entity" + test.want; err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

func TestHTTPFetchDoesNotReadSwitchedProtocol(t *testing.T) {
	src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: test\r\n\r\n")
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.Copy(io.Discard, buffered)
	})
	src.Timeout = time.Second

	result := make(chan error, 1)
	go func() {
		_, err := src.Fetch(context.Background())
		result <- err
	}()
	select {
	case err := <-result:
		requireNoHTTPSecret(t, err)
		if want := "fetch over http: status 101 Switching Protocols"; err.Error() != want {
			t.Errorf("error = %q, want %q", err, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Fetch is still blocked past its timeout")
	}
}

func TestHTTPFetchBoundsAndCleansExcerpt(t *testing.T) {
	src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "bad\r\n\x1b[31m\x00\u202e\xff"+strings.Repeat("é", 1<<20))
	})

	_, err := src.Fetch(context.Background())
	requireNoHTTPSecret(t, err)
	message := err.Error()
	if len(message) > httpExcerptLimit+64 {
		t.Errorf("error is %d bytes long", len(message))
	}
	if strings.ContainsFunc(message, func(r rune) bool { return !unicode.IsPrint(r) || r == unicode.ReplacementChar }) {
		t.Errorf("error has unsafe characters: %q", message)
	}
	if !strings.Contains(message, "bad [31m ?é") || !strings.HasSuffix(message, "...") {
		t.Errorf("error = %q", message)
	}
}

func TestHTTPFetchHidesURLOnTransportFailure(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()

	_, err := HTTP{URL: server.URL + httpSecretPath}.Fetch(context.Background())
	requireNoHTTPSecret(t, err)
}

func TestHTTPFetchHidesEchoInTransportFailure(t *testing.T) {
	src := newHTTPSource(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "%zz"+r.URL.Path)
		w.WriteHeader(http.StatusFound)
	})

	_, err := src.Fetch(context.Background())
	requireNoHTTPSecret(t, err)
}

func TestHTTPFetchRejectsInvalidURL(t *testing.T) {
	for _, rawURL := range []string{
		"",
		httpSecretPath,
		"example.invalid" + httpSecretPath,
		"ftp://example.invalid" + httpSecretPath,
		"http://" + httpSecretPath,
		"http://:80" + httpSecretPath,
		"http:" + httpSecretID,
		"http://example.invalid/%zz" + httpSecretID,
		"http://example.invalid/\x7f" + httpSecretID,
	} {
		_, err := HTTP{URL: rawURL}.Fetch(context.Background())
		requireNoHTTPSecret(t, err)
		if want := "fetch over http: URL is not a valid http or https URL"; err.Error() != want {
			t.Errorf("%q: error = %q, want %q", rawURL, err, want)
		}
	}
}

func TestHTTPFetchHonoursContextAndTimeout(t *testing.T) {
	release := make(chan struct{})
	var requests atomic.Int32
	started := make(chan struct{}, 1)
	src := newHTTPSource(t, func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	})
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	_, err := src.Fetch(ctx)
	requireNoHTTPSecret(t, err)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}

	src.Timeout = 50 * time.Millisecond
	_, err = src.Fetch(context.Background())
	requireNoHTTPSecret(t, err)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}

	before := requests.Load()
	_, err = src.Fetch(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if got := requests.Load(); got != before {
		t.Errorf("sent a request after cancellation")
	}
}

func TestHTTPFetchDefaultTimeout(t *testing.T) {
	if DefaultHTTPTimeout != 15*time.Second {
		t.Errorf("DefaultHTTPTimeout = %v, want 15s", DefaultHTTPTimeout)
	}
}

func TestHTTPFetchDoesNotReplayGETOnClosedConnection(t *testing.T) {
	var requests atomic.Int32
	src := newHTTPSource(t, func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok")
		case 2:
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "replayed")
		}
	})

	got, err := src.Fetch(context.Background())
	if err != nil {
		t.Fatalf("first Fetch: %v", err)
	}
	if string(got) != "ok" {
		t.Fatalf("first body = %q, want ok", got)
	}

	got, err = src.Fetch(context.Background())
	if err == nil {
		t.Fatalf("second Fetch succeeded with %q, want error", got)
	}
	requireNoHTTPSecret(t, err)
	if n := requests.Load(); n != 2 {
		t.Errorf("requests = %d, want 2 (no replay)", n)
	}
}

func TestHTTPFetchRedactsJSONEscapedSecretEchoes(t *testing.T) {
	for name, test := range map[string]struct {
		src  HTTP
		echo string
		leak string
	}{
		"header slash and ampersand": {
			src:  HTTP{Headers: map[string]string{"X-Token": "tok/with+plus=eq&amp"}},
			echo: `tok\/with+plus=eq\u0026amp`,
			leak: "with+plus",
		},
		"query angle brackets": {
			src:  HTTP{Query: map[string]string{"q": "qry/with+plus=eq<tag>"}},
			echo: `qry/with+plus=eq\u003ctag\u003e`,
			leak: "with+plus",
		},
		"json ampersand": {
			src:  HTTP{JSON: map[string]any{"secret": "jsn/with+plus=eq&end"}},
			echo: `jsn/with+plus=eq\u0026end`,
			leak: "with+plus",
		},
		"header slash only": {
			src:  HTTP{Headers: map[string]string{"X-Token": "abcd/efgh"}},
			echo: `bad: abcd\/efgh`,
			leak: "abcd",
		},
		"header quote and backslash": {
			src:  HTTP{Headers: map[string]string{"X-Token": `tok"quote\slash`}},
			echo: `tok\"quote\\slash`,
			leak: "quote",
		},
	} {
		t.Run(name, func(t *testing.T) {
			src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, test.echo)
			})
			src.Headers = test.src.Headers
			src.Query = test.src.Query
			src.JSON = test.src.JSON

			_, err := src.Fetch(context.Background())
			requireNoHTTPSecret(t, err)
			if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(test.leak)) {
				t.Errorf("error reveals %q: %v", test.leak, err)
			}
		})
	}
}

func TestHTTPFetchRedactsJSONNumbersAndKeys(t *testing.T) {
	for name, test := range map[string]struct {
		echo string
		leak string
	}{
		"numeric value": {echo: "bad pin 9876543210", leak: "9876543210"},
		"map key":       {echo: "invalid key mysecretkey", leak: "mysecretkey"},
		"map value":     {echo: "invalid value val12345", leak: "val12345"},
	} {
		t.Run(name, func(t *testing.T) {
			src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, test.echo)
			})
			src.JSON = map[string]any{"pin": 9876543210, "mysecretkey": "val12345"}

			_, err := src.Fetch(context.Background())
			requireNoHTTPSecret(t, err)
			if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(test.leak)) {
				t.Errorf("error reveals %q: %v", test.leak, err)
			}
		})
	}
}

func TestHTTPFetchRejectsInvalidHeadersWithoutName(t *testing.T) {
	for name, test := range map[string]struct {
		headers map[string]string
		auth    func(context.Context, *http.Request) error
		want    string
		forbid  []string
	}{
		"invalid name in Headers": {
			headers: map[string]string{"Bad Header Secret": "hdrval"},
			want:    "fetch over http: invalid header name",
			forbid:  []string{"Bad Header Secret", "hdrval"},
		},
		"invalid value in Headers": {
			headers: map[string]string{"X-Secret": "bad\r\nhdrval"},
			want:    "fetch over http: invalid header value",
			forbid:  []string{"X-Secret", "bad", "hdrval"},
		},
		"invalid name from Authorize": {
			auth: func(_ context.Context, req *http.Request) error {
				req.Header["Bad Auth Header"] = []string{"authval"}
				return nil
			},
			want:   "fetch over http: invalid header name",
			forbid: []string{"Bad Auth Header", "authval"},
		},
		"invalid value from Authorize": {
			auth: func(_ context.Context, req *http.Request) error {
				req.Header["X-Auth-Secret"] = []string{"bad\x7fauthval"}
				return nil
			},
			want:   "fetch over http: invalid header value",
			forbid: []string{"X-Auth-Secret", "bad", "authval"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var called atomic.Bool
			src := newHTTPSource(t, func(http.ResponseWriter, *http.Request) {
				called.Store(true)
			})
			src.Headers = test.headers
			src.Authorize = test.auth

			_, err := src.Fetch(context.Background())
			requireNoHTTPSecret(t, err)
			if err.Error() != test.want {
				t.Errorf("error = %q, want %q", err, test.want)
			}
			for _, s := range test.forbid {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error reveals %q: %v", s, err)
				}
			}
			if called.Load() {
				t.Error("request was sent with invalid header")
			}
		})
	}
}

func TestHTTPFetchClearsGetBodyAfterAuthorize(t *testing.T) {
	var requests atomic.Int32
	var getBodyCalled atomic.Bool
	src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "replayed")
	})
	src.JSON = map[string]any{"secret": httpSecretJSON}
	src.Authorize = func(_ context.Context, req *http.Request) error {
		req.GetBody = func() (io.ReadCloser, error) {
			getBodyCalled.Store(true)
			return io.NopCloser(strings.NewReader(`{"replayed":true}`)), nil
		}
		return nil
	}

	got, err := src.Fetch(context.Background())
	if err == nil {
		t.Fatalf("Fetch succeeded with %q, want error", got)
	}
	requireNoHTTPSecret(t, err)
	if getBodyCalled.Load() {
		t.Error("req.GetBody set by Authorize was called")
	}
	if n := requests.Load(); n != 1 {
		t.Errorf("requests = %d, want 1 (no replay)", n)
	}
}

func TestHTTPFetchRedactsCollapsedWhitespaceSecrets(t *testing.T) {
	const secretVal = "my  super\tsecret  token"
	src := newHTTPSource(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "invalid value: my super secret token")
	})
	src.JSON = map[string]any{"val": secretVal}

	_, err := src.Fetch(context.Background())
	if err == nil {
		t.Fatal("Fetch succeeded, want error")
	}
	for _, part := range []string{"my super", "super secret", "secret token"} {
		if strings.Contains(err.Error(), part) {
			t.Errorf("error leaked %q: %v", part, err)
		}
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("error missing [redacted]: %v", err)
	}
}
