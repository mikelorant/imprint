package destination

import (
	"bytes"
	"context"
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
	httpSecretID   = "s3cret-plugin-id"
	httpSecretPath = "/api/custom_plugins/" + httpSecretID
)

// newHTTPDestination serves handler on a local server and returns a destination
// whose URL carries the secret.
func newHTTPDestination(t *testing.T, handler http.HandlerFunc) HTTP {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return HTTP{URL: server.URL + httpSecretPath}
}

func requireNoSecret(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("Deliver succeeded, want an error")
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		t.Errorf("error chain holds a *url.Error: %v", err)
	}
	for text := err; text != nil; text = errors.Unwrap(text) {
		lower := strings.ToLower(text.Error())
		if strings.Contains(lower, "s3cret") || strings.Contains(lower, "custom_plugins") {
			t.Errorf("error reveals the URL: %v", text)
		}
	}
}

func TestHTTPDeliverPostsRawArtifact(t *testing.T) {
	var requests atomic.Int32
	destination := newHTTPDestination(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		if r.Method != http.MethodPost || r.URL.Path != httpSecretPath {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Content-Type"); got != artifact.MIME {
			t.Errorf("Content-Type = %q, want %q", got, artifact.MIME)
		}
		if r.ContentLength != int64(len(artifact.Bytes)) || len(r.TransferEncoding) != 0 {
			t.Errorf("Content-Length = %d, Transfer-Encoding = %v", r.ContentLength, r.TransferEncoding)
		}
		if !bytes.Equal(body, artifact.Bytes) {
			t.Errorf("body = %q, want %q", body, artifact.Bytes)
		}
	})

	if err := destination.Deliver(context.Background(), artifact); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("requests = %d, want 1", got)
	}
}

func TestHTTPDeliverAcceptsAny2xx(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusNoContent, 299} {
		destination := newHTTPDestination(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		})
		if err := destination.Deliver(context.Background(), artifact); err != nil {
			t.Errorf("status %d: %v", status, err)
		}
	}
}

func TestHTTPDeliverReportsStatusAndBodyOnce(t *testing.T) {
	for _, status := range []int{http.StatusUnprocessableEntity, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		var requests atomic.Int32
		destination := newHTTPDestination(t, func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			http.Error(w, "image is too large", status)
		})

		err := destination.Deliver(context.Background(), artifact)
		requireNoSecret(t, err)
		want := fmt.Sprintf("deliver over http: status %d %s: image is too large", status, http.StatusText(status))
		if err.Error() != want {
			t.Errorf("error = %q, want %q", err, want)
		}
		if got := requests.Load(); got != 1 {
			t.Errorf("status %d: requests = %d, want 1", status, got)
		}
	}
}

func TestHTTPDeliverReportsRateLimit(t *testing.T) {
	for retryAfter, want := range map[string]string{
		"300": "deliver over http: rate limited (status 429), Retry-After: 300: slow down",
		"":    "deliver over http: rate limited (status 429): slow down",
	} {
		destination := newHTTPDestination(t, func(w http.ResponseWriter, _ *http.Request) {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "slow down\n")
		})

		err := destination.Deliver(context.Background(), artifact)
		requireNoSecret(t, err)
		if err.Error() != want {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
}

func TestHTTPDeliverDoesNotFollowRedirects(t *testing.T) {
	var followed atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		followed.Add(1)
	}))
	t.Cleanup(other.Close)

	for _, status := range []int{
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		destination := newHTTPDestination(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+r.URL.Path, status)
		})

		err := destination.Deliver(context.Background(), artifact)
		requireNoSecret(t, err)
		if !strings.Contains(err.Error(), "status "+strconv.Itoa(status)) {
			t.Errorf("error = %q, want status %d", err, status)
		}
	}
	if got := followed.Load(); got != 0 {
		t.Errorf("followed %d redirects", got)
	}
}

func TestHTTPDeliverRedactsEchoedURL(t *testing.T) {
	for name, echo := range map[string]func(r *http.Request) string{
		"full URL":     func(r *http.Request) string { return "http://" + r.Host + r.URL.Path },
		"path":         func(r *http.Request) string { return r.URL.Path },
		"id":           func(*http.Request) string { return "no plugin " + httpSecretID },
		"upper case":   func(*http.Request) string { return strings.ToUpper(httpSecretPath) },
		"JSON escaped": func(*http.Request) string { return strings.ReplaceAll(httpSecretPath, "/", `\/`) },
		"URL encoded":  func(*http.Request) string { return url.QueryEscape(httpSecretPath) },
		"across the excerpt limit": func(*http.Request) string {
			return strings.Repeat("x", httpExcerptLimit-4) + httpSecretID
		},
		"across the read limit": func(*http.Request) string {
			return strings.Repeat("\n", httpBodyLimit-8) + httpSecretID
		},
	} {
		t.Run(name, func(t *testing.T) {
			destination := newHTTPDestination(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", echo(r))
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, echo(r))
			})

			requireNoSecret(t, destination.Deliver(context.Background(), artifact))
		})
	}
}

func TestHTTPDeliverHidesSecretInCutBody(t *testing.T) {
	// padding leaves room bytes of the read limit for what follows it.
	padding := func(room int) string { return strings.Repeat("\n", httpBodyLimit-room) }
	tail := strings.Repeat("\n", 100)
	// Trimming a URL's length off a cut body would end it inside these secrets,
	// keeping keep bytes of the ID; urlLength is only known to the handler.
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
			body:    "unknown plugin " + httpSecretID + marker,
			dropped: true,
			want:    ": unknown plugin [redacted]",
		},
		"dropped, part of the secret": {
			body:    "unknown plugin " + strings.ToUpper(httpSecretID[:9]),
			dropped: true,
			want:    ": unknown plugin",
		},
		"dropped, part of the path": {
			body:    "no route " + httpSecretPath[:len(httpSecretPath)-2],
			dropped: true,
			want:    ": no route /api/[redacted]/",
		},
	} {
		t.Run(name, func(t *testing.T) {
			destination := newHTTPDestination(t, func(w http.ResponseWriter, r *http.Request) {
				urlLength := len("http://" + r.Host + r.URL.Path)
				fill := padding(urlLength + keep)
				if test.dropped {
					fill = strings.Repeat("\n", urlLength-keep)
				}
				body := strings.Replace(test.body, marker, fill, 1)
				if test.dropped {
					// Returning short of this length closes the connection.
					w.Header().Set("Content-Length", strconv.Itoa(len(body)+500))
				}
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, body)
			})

			err := destination.Deliver(context.Background(), artifact)
			requireNoSecret(t, err)
			if want := "deliver over http: status 422 Unprocessable Entity" + test.want; err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

func TestHTTPDeliverKeepsRouteWordsReadable(t *testing.T) {
	const id = "7b1c9e42-5a3d-4f8e-9c06-2d4b8a1f6e35"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, "Invalid image for plugin_settings "+strings.ToUpper(id)+" at "+r.URL.Path)
	}))
	t.Cleanup(server.Close)

	destination := HTTP{URL: server.URL + "/api/plugin_settings/" + id + "/image"}
	err := destination.Deliver(context.Background(), artifact)
	want := "deliver over http: status 422 Unprocessable Entity: Invalid image for plugin_settings [redacted] at [redacted]"
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestHTTPDeliverDoesNotReadSwitchedProtocol(t *testing.T) {
	destination := newHTTPDestination(t, func(w http.ResponseWriter, _ *http.Request) {
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: test\r\n\r\n")
		// Hold the connection open until the client drops it.
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.Copy(io.Discard, buffered)
	})
	destination.Timeout = time.Second

	result := make(chan error, 1)
	go func() { result <- destination.Deliver(context.Background(), artifact) }()
	select {
	case err := <-result:
		requireNoSecret(t, err)
		if want := "deliver over http: status 101 Switching Protocols"; err.Error() != want {
			t.Errorf("error = %q, want %q", err, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Deliver is still blocked past its timeout")
	}
}

func TestHTTPDeliverBoundsAndCleansExcerpt(t *testing.T) {
	destination := newHTTPDestination(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "bad\r\n\x1b[31m\x00\u202e\xff"+strings.Repeat("é", 1<<20))
	})

	err := destination.Deliver(context.Background(), artifact)
	requireNoSecret(t, err)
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

func TestHTTPDeliverHidesURLOnTransportFailure(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()

	requireNoSecret(t, HTTP{URL: server.URL + httpSecretPath}.Deliver(context.Background(), artifact))
}

func TestHTTPDeliverHidesEchoInTransportFailure(t *testing.T) {
	destination := newHTTPDestination(t, func(w http.ResponseWriter, r *http.Request) {
		// net/http quotes an unparsable Location in its error.
		w.Header().Set("Location", "%zz"+r.URL.Path)
		w.WriteHeader(http.StatusFound)
	})

	requireNoSecret(t, destination.Deliver(context.Background(), artifact))
}

func TestHTTPDeliverRejectsInvalidURL(t *testing.T) {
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
		err := HTTP{URL: rawURL}.Deliver(context.Background(), artifact)
		requireNoSecret(t, err)
		if want := "deliver over http: URL is not a valid http or https URL"; err.Error() != want {
			t.Errorf("%q: error = %q, want %q", rawURL, err, want)
		}
	}
}

func TestHTTPDeliverHonoursContextAndTimeout(t *testing.T) {
	release := make(chan struct{})
	var requests atomic.Int32
	started := make(chan struct{}, 1)
	destination := newHTTPDestination(t, func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	})
	// Runs before the server's Close, which waits for the handlers.
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	err := destination.Deliver(ctx, artifact)
	requireNoSecret(t, err)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}

	destination.Timeout = 50 * time.Millisecond
	err = destination.Deliver(context.Background(), artifact)
	requireNoSecret(t, err)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}

	before := requests.Load()
	err = destination.Deliver(ctx, artifact)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if got := requests.Load(); got != before {
		t.Errorf("sent a request after cancellation")
	}
}

func TestHTTPDeliverRedactsEscapedURLSecrets(t *testing.T) {
	const (
		segSecret   = "bar-secret-999"
		querySecret = "qval/secret-888"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		escapedQuery := url.QueryEscape(querySecret)
		slashEscaped := `foo\/` + segSecret
		jsonSlash := `qval\/secret-888`
		_, _ = fmt.Fprintf(w, `{"error":"bad tok %s and %s and %s"}`, slashEscaped, escapedQuery, jsonSlash)
	}))
	defer server.Close()

	target := server.URL + "/foo/" + segSecret + "?k=" + url.QueryEscape(querySecret)
	err := HTTP{URL: target}.Deliver(context.Background(), artifact)
	if err == nil {
		t.Fatal("Deliver succeeded, want error")
	}
	for _, secret := range []string{segSecret, querySecret, url.QueryEscape(querySecret), `foo\/` + segSecret, `qval\/secret-888`} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaked %q: %v", secret, err)
		}
	}
}

func TestHTTPDeliverRedactsCollapsedWhitespaceSecrets(t *testing.T) {
	secret := "my  super\tsecret  token"
	got := excerpt("invalid value: my super secret token", []string{secret}, false)
	if strings.Contains(got, "my") || strings.Contains(got, "super") || strings.Contains(got, "token") {
		t.Fatalf("excerpt leaked whitespace-collapsed secret: %q", got)
	}
	if !strings.Contains(got, "[redacted]") {
		t.Fatalf("excerpt missing [redacted]: %q", got)
	}
}
