package oauth

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mikelorant/imprint/internal/tokenstore"
)

const (
	entropyBytes = 32 // 256 bits for state and PKCE verifier
	maxPasteLine = 8 << 10
)

// LoginOptions controls interactive OAuth 2.0 login.
type LoginOptions struct {
	TargetURL string                              // expanded source URL whose origin is bound at login
	NoBrowser bool                                // print authorize URL instead of opening a browser
	Manual    bool                                // skip local callback listener; read code or URL from Input
	Timeout   time.Duration                       // <= 0 means DefaultLoginTimeout
	Input     io.Reader                           // stdin for paste fallback (nil disables stdin wait); if loopback or timeout wins, the reader goroutine stays blocked until EOF/newline
	Output    io.Writer                           // stderr for prompts and status (nil means io.Discard)
	OpenURL   func(context.Context, string) error // nil uses platform opener (open / xdg-open)
}

// Login runs the interactive OAuth 2.0 authorization-code flow, exchanges the
// received code immediately, and persists the resulting refresh token bound to
// opts.TargetURL's origin and Config.TokenURL.
func (o *OAuth2) Login(ctx context.Context, opts LoginOptions) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("oauth: %w", err)
	}
	cfg, err := validateConfig(o.Config, o.Store != nil)
	if err != nil {
		return err
	}
	origin, err := CanonicalOrigin(opts.TargetURL)
	if err != nil {
		return fmt.Errorf("oauth: invalid target URL: %w", err)
	}
	store, err := o.resolveStore(cfg.Name)
	if err != nil {
		return err
	}

	out := opts.Output
	if out == nil {
		out = io.Discard
	}
	var outMu sync.Mutex
	outPrintf := func(format string, args ...any) {
		outMu.Lock()
		defer outMu.Unlock()
		_, _ = fmt.Fprintf(out, format, args...)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultLoginTimeout
	}
	loginCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	state, err := randomToken(entropyBytes)
	if err != nil {
		return fmt.Errorf("oauth: generate state: %w", err)
	}

	var verifier, challenge string
	if cfg.PKCE {
		verifier, err = randomToken(entropyBytes)
		if err != nil {
			return fmt.Errorf("oauth: generate PKCE verifier: %w", err)
		}
		sum := sha256.Sum256([]byte(verifier))
		challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	}

	secrets := o.baseSecrets(cfg)
	secrets.addEncoded(1, state)
	if verifier != "" {
		secrets.addEncoded(1, verifier)
	}

	authorizeURL, err := buildAuthorizeURL(cfg, state, challenge)
	if err != nil {
		return err
	}

	redirectParsed, err := url.Parse(cfg.redirectURL)
	if err != nil {
		return errors.New("oauth: invalid redirect URL")
	}

	useLoopback := !opts.Manual && isLoopbackHTTPURL(redirectParsed)
	if !useLoopback && opts.Input == nil {
		return errors.New("oauth: manual login requires an input reader")
	}

	type authOutcome struct {
		code string
		err  error
	}
	resultCh := make(chan authOutcome, 2)
	var sendOnce sync.Once
	deliver := func(code string, err error) {
		sendOnce.Do(func() {
			resultCh <- authOutcome{code: code, err: err}
		})
	}

	var srv *http.Server
	var ln net.Listener
	if useLoopback {
		listenAddr, err := loopbackListenAddr(redirectParsed)
		if err != nil {
			return err
		}
		ln, err = net.Listen("tcp", listenAddr)
		if err != nil {
			return fmt.Errorf("oauth: listen on %s: %w", listenAddr, err)
		}
		callbackPath := redirectParsed.EscapedPath()
		if callbackPath == "" {
			callbackPath = "/"
		}
		srv = &http.Server{
			ReadHeaderTimeout: 5 * time.Second,
			Handler:           callbackHandler(callbackPath, state, secrets, deliver),
		}
		go func() {
			_ = srv.Serve(ln)
		}()
		defer func() {
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer shutdownCancel()
			_ = srv.Shutdown(shutdownCtx)
			_ = ln.Close()
		}()
	}

	outPrintf("Authorizing OAuth 2.0 login:\n")
	outPrintf("  API origin: %s\n", origin)
	outPrintf("  Token URL:  %s\n", displayTokenURL(cfg.tokenURL))
	outPrintf("  Authorize:  %s\n", authorizeURL)

	if !opts.NoBrowser && !opts.Manual {
		opener := opts.OpenURL
		if opener == nil {
			opener = openURL
		}
		if err := opener(loginCtx, authorizeURL); err != nil {
			outPrintf("Could not open browser automatically; open the authorize URL above manually.\n")
		}
	}

	if opts.Input != nil {
		if useLoopback {
			outPrintf("Waiting for callback on %s (or paste the callback URL / code below):\n", cfg.redirectURL)
		} else {
			outPrintf("Paste the callback URL or authorization code:\n")
		}
		pasteReader := bufio.NewReader(opts.Input)
		go func() {
			for {
				code, err := readPastedCode(pasteReader, state, secrets)
				if err != nil {
					if errors.Is(err, io.EOF) {
						if useLoopback {
							return
						}
						deliver("", err)
						return
					}
					if useLoopback {
						outPrintf("Ignoring pasted input: %v\n", err)
						continue
					}
					deliver("", err)
					return
				}
				deliver(code, nil)
				return
			}
		}()
	}

	var code string
	select {
	case <-loginCtx.Done():
		return fmt.Errorf("oauth: login aborted: %w", loginCtx.Err())
	case outcome := <-resultCh:
		if outcome.err != nil {
			return outcome.err
		}
		code = outcome.code
	}

	secrets.addEncoded(1, code)

	params := url.Values{}
	params.Set("grant_type", "authorization_code")
	params.Set("code", code)
	params.Set("redirect_uri", cfg.redirectURL)
	if verifier != "" {
		params.Set("code_verifier", verifier)
	}

	tokens, err := o.exchangeToken(loginCtx, cfg, params, secrets)
	if err != nil {
		return err
	}
	if tokens.refreshToken == "" {
		return errors.New("oauth: token response missing refresh_token")
	}

	now := o.now().UTC()
	rec := tokenstore.Record{
		RefreshToken: tokens.refreshToken,
		APIOrigin:    origin,
		TokenURL:     cfg.tokenURL,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	// Persist the exchanged refresh token even if loginCtx was cancelled or timed out.
	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(loginCtx), 5*time.Second)
	defer saveCancel()
	if err := store.Save(saveCtx, rec); err != nil {
		return fmt.Errorf("oauth: save token record: %w", err)
	}
	return nil
}

func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func buildAuthorizeURL(cfg validatedConfig, state, challenge string) (string, error) {
	u, err := url.Parse(cfg.authorizeURL)
	if err != nil {
		return "", errors.New("oauth: invalid authorize URL")
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cfg.ClientID)
	q.Set("redirect_uri", cfg.redirectURL)
	q.Set("state", state)
	if cfg.Scope != "" {
		q.Set("scope", cfg.Scope)
	}
	if challenge != "" {
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
	}
	keys := make([]string, 0, len(cfg.AuthorizeParams))
	for k := range cfg.AuthorizeParams {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		q.Set(k, cfg.AuthorizeParams[k])
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func loopbackListenAddr(u *url.URL) (string, error) {
	port := u.Port()
	if port == "" {
		return "", errors.New("oauth: loopback redirect URL must specify a port")
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return net.JoinHostPort("127.0.0.1", port), nil
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !addr.IsLoopback() || addr.Is4In6() || addr.Zone() != "" {
		return "", errors.New("oauth: redirect URL host is not a strict loopback address")
	}
	return net.JoinHostPort(addr.String(), port), nil
}

func setCallbackHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Type", "text/plain; charset=utf-8")
}

func callbackHandler(callbackPath, expectedState string, secrets *secretCollector, deliver func(string, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setCallbackHeaders(w)
		if r.URL.EscapedPath() != callbackPath {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "Not found.\n")
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, "Method not allowed.\n")
			return
		}
		q := r.URL.Query()
		states := q["state"]
		if len(states) != 1 || subtle.ConstantTimeCompare([]byte(states[0]), []byte(expectedState)) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "Invalid authorization state.\n")
			return
		}
		if errCode := q.Get("error"); errCode != "" {
			secrets.addEncoded(1, q["code"]...)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "Authorization denied. You may close this tab.\n")
			msg := fmt.Sprintf("oauth: authorization failed: %s", excerpt(errCode, secrets.list(), false))
			if desc := q.Get("error_description"); desc != "" {
				msg += ": " + excerpt(desc, secrets.list(), false)
			}
			deliver("", errors.New(msg))
			return
		}
		codes := q["code"]
		if len(codes) > 1 {
			secrets.addEncoded(1, codes...)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "Invalid authorization code.\n")
			return
		}
		if len(codes) == 0 || codes[0] == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "Missing authorization code.\n")
			return
		}
		code := codes[0]
		secrets.addEncoded(1, code)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "Authorization received. You may close this tab.\n")
		deliver(code, nil)
	})
}

var errPasteTooLong = errors.New("paste line exceeds limit")

func readPastedCode(reader *bufio.Reader, expectedState string, secrets *secretCollector) (string, error) {
	line, err := readBoundedLine(reader, maxPasteLine)
	if err != nil {
		if errors.Is(err, errPasteTooLong) {
			return "", errors.New("oauth: pasted authorization input exceeds size limit")
		}
		if line == "" {
			if errors.Is(err, io.EOF) {
				return "", io.EOF
			}
			return "", errors.New("oauth: could not read pasted code")
		}
	}
	line = strings.TrimSpace(line)
	if line == "" {
		if errors.Is(err, io.EOF) {
			return "", io.EOF
		}
		return "", errors.New("oauth: pasted authorization code is empty")
	}
	return parsePastedInput(line, expectedState, secrets)
}

func readBoundedLine(r *bufio.Reader, limit int) (string, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			if err == bufio.ErrBufferFull {
				// Discard remainder of the oversized line so a retry reads cleanly.
				for err == bufio.ErrBufferFull {
					_, err = r.ReadSlice('\n')
				}
				return "", errPasteTooLong
			}
			// Allow up to limit bytes before trailing CR/LF.
			combined := append(buf, frag...)
			if len(strings.TrimRight(string(combined), "\r\n")) > limit {
				return "", errPasteTooLong
			}
			return string(combined), err
		}
		buf = append(buf, frag...)
		if err != bufio.ErrBufferFull {
			return string(buf), err
		}
	}
}

func displayTokenURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String()
}

func parsePastedInput(raw, expectedState string, secrets *secretCollector) (string, error) {
	var u *url.URL
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil {
			return "", errors.New("oauth: pasted callback URL could not be parsed")
		}
		u = parsed
	} else if strings.Contains(raw, "?") {
		if parsed, err := url.Parse("http://" + raw); err == nil {
			q := parsed.Query()
			if q.Has("code") || q.Has("state") || q.Has("error") {
				u = parsed
			}
		}
	}
	if u != nil {
		q := u.Query()
		secrets.addEncoded(1, q["code"]...)
		states := q["state"]
		if len(states) != 1 || subtle.ConstantTimeCompare([]byte(states[0]), []byte(expectedState)) != 1 {
			return "", errors.New("oauth: pasted callback URL has invalid state")
		}
		if errCode := q.Get("error"); errCode != "" {
			msg := fmt.Sprintf("oauth: authorization failed: %s", excerpt(errCode, secrets.list(), false))
			if desc := q.Get("error_description"); desc != "" {
				msg += ": " + excerpt(desc, secrets.list(), false)
			}
			return "", errors.New(msg)
		}
		codes := q["code"]
		if len(codes) > 1 {
			return "", errors.New("oauth: pasted callback URL has duplicate code")
		}
		if len(codes) == 0 || codes[0] == "" {
			return "", errors.New("oauth: pasted callback URL is missing code")
		}
		return codes[0], nil
	}
	secrets.addEncoded(1, raw)
	return raw, nil
}

var openURL = defaultOpenURL

func defaultOpenURL(_ context.Context, rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "linux":
		cmd = exec.Command("xdg-open", rawURL)
	default:
		return errors.New("unsupported platform for opening a browser")
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
