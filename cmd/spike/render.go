package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-webengine/engine"
)

// packageHost is the virtual origin a content package is served from. The
// engine only loads <script src>, fetch() and XHR over http(s), so file: URLs
// under Engine.FileRoot cannot serve a whole package. The .invalid TLD never
// resolves (RFC 2606).
const packageHost = "package.invalid"

// maxAssetBytes bounds a single package file.
const maxAssetBytes = 16 << 20

// engineLogPrefix starts every diagnostic of the engine's own. A console line
// starts with its level ("log: ", "error: "), so a page cannot forge one.
const engineLogPrefix = "engine: "

type renderOptions struct {
	Dir     string // package root
	HTML    string // document path, relative to Dir
	Width   int
	Height  int
	Timeout time.Duration // whole render; scripts get half of it
	View    *documentView // nil renders HTML verbatim
}

type renderResult struct {
	Image *image.RGBA
	// Refused lists the URLs the render asked for and did not get.
	Refused []string
	// Log holds console output and script diagnostics.
	Log []string
}

// packageFetcher answers every URL the engine requests: it serves files under
// the package root and refuses everything else. It is not the only way a page
// reaches the filesystem: the script parser opens a sourceMappingURL itself when
// it is a file: URL or has no scheme (see docs/m0-renderer.md), so packages
// must be trusted.
type packageFetcher struct {
	root *os.Root // refuses ".." and symlinks that leave the root

	mu      sync.Mutex
	refused []string
	log     []string
}

func (p *packageFetcher) read(u *url.URL) ([]byte, error) {
	data, err := p.readFile(u)
	if err != nil {
		p.refuse(u)
	}
	return data, err
}

func (p *packageFetcher) refuse(u *url.URL) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refused = append(p.refused, u.String())
}

func (p *packageFetcher) readFile(u *url.URL) ([]byte, error) {
	if u.Scheme != "http" || u.Host != packageHost {
		return nil, fmt.Errorf("external network access is disabled: %s", u.Redacted())
	}
	name := strings.TrimPrefix(u.Path, "/")
	info, err := p.root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrInvalid)
	}
	f, err := p.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxAssetBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAssetBytes {
		return nil, fmt.Errorf("%s: larger than %d bytes", name, maxAssetBytes)
	}
	return data, nil
}

// fetch is Engine.Fetcher: documents, stylesheets, images and fonts.
func (p *packageFetcher) fetch(_ context.Context, rawURL string) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", err
	}
	data, err := p.read(u)
	if err != nil {
		return nil, "", err
	}
	return data, mime.TypeByExtension(path.Ext(u.Path)), nil
}

// RoundTrip backs Engine.Client, which the engine uses for scripts, fetch()
// and XHR without consulting Engine.Fetcher.
func (p *packageFetcher) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		p.refuse(req.URL)
		return nil, fmt.Errorf("method %s is not allowed", req.Method)
	}
	data, err := p.read(req.URL)
	status := http.StatusOK
	switch {
	case errors.Is(err, fs.ErrNotExist):
		status = http.StatusNotFound
	case err != nil:
		return nil, err
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": {mime.TypeByExtension(path.Ext(req.URL.Path))}},
		Body:       io.NopCloser(strings.NewReader(string(data))),
		Request:    req,
	}, nil
}

func (p *packageFetcher) logLine(line string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, line)
}

// failures reports what went wrong in a render the engine completed anyway: its
// own diagnostics, assets it did not get, and a render long enough to have
// spent the script budget, after which the engine drops remaining scripts and
// timers without a word. Console output is not a failure. What the engine
// hides altogether is listed in docs/m0-renderer.md.
//
// Every diagnostic counts, including "modules: bundled": the engine reports
// success for a module script whose imports, or own src, it could not fetch.
func failures(log, refused []string, took, scriptBudget time.Duration) error {
	var errs []error
	for _, line := range log {
		if strings.HasPrefix(line, engineLogPrefix) {
			errs = append(errs, errors.New(line))
		}
	}
	for _, u := range refused {
		errs = append(errs, fmt.Errorf("asset not loaded: %s", u))
	}
	if took >= scriptBudget {
		errs = append(errs, fmt.Errorf("render took %v, so scripts may have been cut off at their %v budget",
			took.Round(time.Millisecond), scriptBudget))
	}
	return errors.Join(errs...)
}

// render draws the package document at exactly Width x Height. It fails on the
// errors that failures reports. The result carries the image and diagnostics
// with such an error, and when the output height is wrong.
func render(ctx context.Context, opts renderOptions) (renderResult, error) {
	if opts.Width <= 0 || opts.Height <= 0 || opts.Timeout <= 0 {
		return renderResult{}, errors.New("width, height and timeout must be positive")
	}
	root, err := os.OpenRoot(opts.Dir)
	if err != nil {
		return renderResult{}, fmt.Errorf("open package: %w", err)
	}
	defer root.Close()

	html, err := root.ReadFile(opts.HTML)
	if err != nil {
		return renderResult{}, fmt.Errorf("read document: %w", err)
	}

	if opts.View != nil {
		if html, err = compose(opts.HTML, html, opts.View); err != nil {
			return renderResult{}, err
		}
	}

	pkg := &packageFetcher{root: root}
	e := engine.New()
	e.Fetcher = pkg.fetch
	e.Client = &http.Client{Transport: pkg}
	e.JSTimeout = opts.Timeout / 2
	e.JSLog = pkg.logLine
	e.PreferredColorScheme = "light" // the engine's own default is dark

	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	base := (&url.URL{Scheme: "http", Host: packageHost, Path: "/" + path.Clean(opts.HTML)}).String()
	type outcome struct {
		img *image.RGBA
		err error
	}
	// Layout and paint do not observe ctx, so a stalled render is abandoned.
	done := make(chan outcome, 1)
	start := time.Now()
	go func() {
		img, _, err := e.RenderHTML(ctx, string(html), base, image.Rect(0, 0, opts.Width, opts.Height))
		done <- outcome{img, err}
	}()

	var out outcome
	select {
	case out = <-done:
	case <-ctx.Done():
		return renderResult{}, fmt.Errorf("render: %w", ctx.Err())
	}
	if out.err != nil {
		return renderResult{}, fmt.Errorf("render: %w", out.err)
	}
	if err := ctx.Err(); err != nil {
		return renderResult{}, fmt.Errorf("render: %w", err)
	}
	took := time.Since(start)

	pkg.mu.Lock()
	defer pkg.mu.Unlock()
	res := renderResult{Image: out.img, Refused: slices.Clone(pkg.refused), Log: slices.Clone(pkg.log)}
	if err := failures(res.Log, res.Refused, took, e.JSTimeout); err != nil {
		return res, fmt.Errorf("render: %w", err)
	}
	if size := out.img.Bounds().Size(); size.X != opts.Width || size.Y != opts.Height {
		return res, fmt.Errorf("output is %dx%d, want %dx%d", size.X, size.Y, opts.Width, opts.Height)
	}
	return res, nil
}
