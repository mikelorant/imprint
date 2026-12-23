// Package render draws a composed document with go-webengine, serving only the
// files of its content package, and fails on the script and asset errors the
// engine would otherwise render through.
package render

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/go-webengine/engine"

	"github.com/mikelorant/imprint/internal/compose"
)

// engineLogPrefix starts every diagnostic of the engine's own. A console line
// starts with its level ("log: ", "error: "), so a page cannot forge one.
const engineLogPrefix = "engine: "

// Renderer turns a composed Document into an image.
type Renderer interface {
	Render(ctx context.Context, doc compose.Document) (image.Image, error)
}

// Error carries diagnostics from a render that failed strict checks.
// Image holds the partial RGBA output when the engine finished before strict
// checks failed (nil on timeout/cancellation), so probes can inspect it while
// WebEngine.Render still returns (nil, err).
type Error struct {
	Err     error
	Log     []string // console output and engine diagnostics
	Refused []string // URLs the render asked for and did not get
	Image   *image.RGBA
}

func (e *Error) Error() string { return e.Err.Error() }

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error { return e.Err }

// WebEngine renders HTML/CSS/JS documents using go-webengine v0.51.0.
type WebEngine struct {
	Logger *slog.Logger // non-fatal console output; nil discards
}

var _ Renderer = (*WebEngine)(nil)

// localZone guards time.Local, which is the only timezone the engine's Date
// can read. Every render holds it, so renders in one process run one at a time.
var localZone sync.Mutex

// useLocation makes loc, unless nil, the process's local zone until the
// returned function is called.
func useLocation(loc *time.Location) (restore func()) {
	localZone.Lock()
	if loc == nil || loc == time.Local {
		return localZone.Unlock
	}
	previous := time.Local
	time.Local = loc
	return func() {
		time.Local = previous
		localZone.Unlock()
	}
}

// Render draws doc with a viewport of doc.Width x doc.Height. The image is
// taller when the page overflows; enforcing the size is the encoder's job.
//
// A render that fails returns a *Error and no image: the engine logged a
// diagnostic of its own, an asset was not served, the render lasted as long as
// the script budget (half of doc.Timeout), or doc.Timeout or ctx expired. What
// the engine hides altogether is listed in docs/m0-renderer.md. A render still
// running at the deadline is abandoned and keeps running until the process
// exits.
func (w *WebEngine) Render(ctx context.Context, doc compose.Document) (image.Image, error) {
	if doc.Width <= 0 || doc.Height <= 0 || doc.Timeout <= 0 {
		return nil, errors.New("render: width, height and timeout must be positive")
	}
	root, err := os.OpenRoot(doc.Root)
	if err != nil {
		return nil, fmt.Errorf("render: open package: %w", err)
	}
	defer root.Close()

	restore := useLocation(doc.Location)
	defer restore()

	pkg := &packageFetcher{root: root}
	e := engine.New()
	e.Fetcher = pkg.fetch
	e.Client = &http.Client{Transport: pkg}
	e.DisableJS = !doc.JavaScript
	e.JSTimeout = doc.Timeout / 2
	e.JSLog = func(line string) {
		pkg.logLine(line)
		w.logConsole(ctx, line)
	}
	e.PreferredColorScheme = "light" // the engine's own default is dark

	ctx, cancel := context.WithTimeout(ctx, doc.Timeout)
	defer cancel()
	fail := func(err error, img *image.RGBA) (image.Image, error) {
		log, refused := pkg.diagnostics()
		return nil, &Error{Err: fmt.Errorf("render: %w", err), Log: log, Refused: refused, Image: img}
	}
	if err := ctx.Err(); err != nil {
		return fail(err, nil)
	}

	base := (&url.URL{Scheme: "http", Host: packageHost, Path: "/" + path.Clean(doc.BasePath)}).String()
	type outcome struct {
		img *image.RGBA
		err error
	}
	// Layout and paint do not observe ctx, so a stalled render is abandoned.
	done := make(chan outcome, 1)
	start := time.Now()
	go func() {
		img, _, err := e.RenderHTML(ctx, string(doc.HTML), base, image.Rect(0, 0, doc.Width, doc.Height))
		done <- outcome{img, err}
	}()

	var out outcome
	select {
	case out = <-done:
	case <-ctx.Done():
		return fail(ctx.Err(), nil)
	}
	took := time.Since(start)
	if err := ctx.Err(); err != nil {
		return fail(err, nil)
	}
	if out.err != nil {
		return fail(out.err, nil)
	}

	var scriptBudget time.Duration // zero when no script can run
	if doc.JavaScript {
		scriptBudget = e.JSTimeout
	}
	log, refused := pkg.diagnostics()
	if err := failures(log, refused, took, scriptBudget); err != nil {
		return fail(err, out.img)
	}
	return out.img, nil
}

// logConsole passes a page's console line to the logger. The engine's own
// diagnostics are left out: they are returned in the render's error.
func (w *WebEngine) logConsole(ctx context.Context, line string) {
	if w.Logger == nil || strings.HasPrefix(line, engineLogPrefix) {
		return
	}
	level := slog.LevelDebug
	if strings.HasPrefix(line, "warn: ") || strings.HasPrefix(line, "error: ") {
		level = slog.LevelWarn
	}
	w.Logger.Log(ctx, level, "console", "line", line)
}

// failures reports what went wrong in a render the engine completed anyway: its
// own diagnostics, assets it did not get, and a render long enough to have
// spent a non-zero script budget, after which the engine drops remaining
// scripts and timers without a word. Console output is not a failure.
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
	if scriptBudget > 0 && took >= scriptBudget {
		errs = append(errs, fmt.Errorf("render took %v, so scripts may have been cut off at their %v budget",
			took.Round(time.Millisecond), scriptBudget))
	}
	return errors.Join(errs...)
}
