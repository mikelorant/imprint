package render

import (
	"context"
	"errors"
	"fmt"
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
	"syscall"
)

// packageHost is the virtual origin a content package is served from. The
// engine only loads <script src>, fetch() and XHR over http(s), so file: URLs
// under Engine.FileRoot cannot serve a whole package. The .invalid TLD never
// resolves (RFC 2606).
const packageHost = "package.invalid"

// maxAssetBytes bounds a single package file.
const maxAssetBytes = 16 << 20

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
	// Without O_NONBLOCK, opening a FIFO waits for a writer.
	f, err := p.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrInvalid)
	}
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

// diagnostics returns the log lines and refused URLs recorded so far. An
// abandoned render may still be adding to them.
func (p *packageFetcher) diagnostics() (log, refused []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.log), slices.Clone(p.refused)
}
