package render

import (
	"context"
	"errors"
	"image"
	"image/color"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mikelorant/imprint/internal/compose"
)

var (
	white = color.RGBA{0xff, 0xff, 0xff, 0xff}
	black = color.RGBA{0x00, 0x00, 0x00, 0xff}
	grey  = color.RGBA{0x55, 0x55, 0x55, 0xff}
)

// consoleLog is a slog.Handler that keeps the console lines a render logs.
type consoleLog struct {
	mu     sync.Mutex
	lines  []string
	levels []slog.Level
}

func (c *consoleLog) Enabled(context.Context, slog.Level) bool { return true }
func (c *consoleLog) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *consoleLog) WithGroup(string) slog.Handler            { return c }

func (c *consoleLog) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "line" {
			c.lines = append(c.lines, a.Value.String())
			c.levels = append(c.levels, r.Level)
		}
		return true
	})
	return nil
}

func (c *consoleLog) logged() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.lines)
}

// writeFiles writes name/content pairs under a fresh directory.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// document is the file html of the package dir, verbatim, at 800x480.
func document(t *testing.T, dir, html string) compose.Document {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, html))
	if err != nil {
		t.Fatal(err)
	}
	return compose.Document{
		HTML: data, Root: dir, BasePath: html,
		Width: 800, Height: 480, JavaScript: true, Timeout: 20 * time.Second,
	}
}

// renderDocument renders doc and returns the console lines it logged.
func renderDocument(t *testing.T, doc compose.Document) (*image.RGBA, []string, error) {
	t.Helper()
	console := &consoleLog{}
	img, err := (&WebEngine{Logger: slog.New(console)}).Render(context.Background(), doc)
	if err != nil {
		if img != nil {
			t.Fatalf("render returned an image with error %v", err)
		}
		return nil, console.logged(), err
	}
	return img.(*image.RGBA), console.logged(), nil
}

func renderPackage(t *testing.T, dir, html string) (*image.RGBA, []string) {
	t.Helper()
	img, console, err := renderDocument(t, document(t, dir, html))
	if err != nil {
		t.Fatalf("render %s: %v\nconsole: %q", html, err, console)
	}
	return img, console
}

// renderFailing renders a package that must fail after the engine has drawn
// it, and returns the diagnostics and image that come with the error.
func renderFailing(t *testing.T, dir, html string) *Error {
	t.Helper()
	_, console, err := renderDocument(t, document(t, dir, html))
	var failed *Error
	if !errors.As(err, &failed) {
		t.Fatalf("render %s: error %v is not a *Error\nconsole: %q", html, err, console)
	}
	if failed.Image == nil {
		t.Fatalf("render %s: %v", html, err)
	}
	return failed
}

func wantPixel(t *testing.T, img *image.RGBA, x, y int, want color.RGBA) {
	t.Helper()
	if got := img.RGBAAt(x, y); got != want {
		t.Errorf("pixel (%d,%d) = %v, want %v", x, y, got, want)
	}
}

const box = `<style>body{margin:0} #b{width:40px;height:40px}</style><div id="b"></div>`

const paintBox = `document.getElementById("b").style.background = "#000000";`

func TestWebEngineRendersComposedTemplate(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"pages/index.html": `<link rel="stylesheet" href="box.css"><div id="b"></div>
<script>document.getElementById("b").style.width = {{.Data.width}} + "px";</script>`,
		"pages/box.css": `body { margin: 0 } #b { height: 40px; background: #000000 }`,
	})
	tmpl, err := compose.NewHTMLTemplate(dir, "pages/index.html", true, 20*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := tmpl.Compose(context.Background(), map[string]any{"width": 40},
		compose.RenderContext{Width: 320, Height: 200})
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := renderDocument(t, doc)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := img.Bounds(), image.Rect(0, 0, 320, 200); got != want {
		t.Errorf("bounds = %v, want %v", got, want)
	}
	// The stylesheet resolves against the template's directory.
	wantPixel(t, img, 39, 39, black)
	wantPixel(t, img, 40, 39, white)
}

func TestWebEngineJavaScriptDisabled(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"index.html": box + "<script>" + paintBox + `</script><script src="no.js"></script>`,
	})
	doc := document(t, dir, "index.html")
	doc.JavaScript = false
	img, _, err := renderDocument(t, doc)
	if err != nil {
		t.Fatal(err)
	}
	wantPixel(t, img, 20, 20, white)
}

func TestWebEngineStrictFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		html string
		want string // part of the error
	}{
		"syntax error":       {`<script>var = ;</script>`, "compile inline#1"},
		"runtime error":      {`<script>missing();</script>`, "missing is not defined"},
		"timer error":        {`<script>setTimeout(function () { missing(); }, 10)</script>`, "missing is not defined"},
		"callback error":     {`<script>addEventListener("load", function () { missing(); })</script>`, "missing is not defined"},
		"missing stylesheet": {`<link rel="stylesheet" href="no.css">`, "/no.css"},
		"missing font":       {`<style>@font-face { font-family: F; src: url(no.ttf) }</style>`, "/no.ttf"},
		"missing image":      {`<img src="no.png">`, "/no.png"},
		"missing script":     {`<script src="no.js"></script>`, "/no.js"},
		"missing fetch":      {`<script>fetch("no.json")</script>`, "/no.json"},
		"POST":               {`<script>fetch("post", {method: "POST", body: "x"})</script>`, "/post"},
	} {
		t.Run(name, func(t *testing.T) {
			failed := renderFailing(t, writeFiles(t, map[string]string{"index.html": tc.html}), "index.html")
			if !strings.Contains(failed.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", failed, tc.want)
			}
		})
	}
}

func TestWebEngineConsoleOutput(t *testing.T) {
	dir := writeFiles(t, map[string]string{"index.html": `<script>
console.log("a"); console.warn("b"); console.error("c");</script>`})
	console := &consoleLog{}
	if _, err := (&WebEngine{Logger: slog.New(console)}).Render(context.Background(), document(t, dir, "index.html")); err != nil {
		t.Fatal(err)
	}
	if want := []string{"log: a", "warn: b", "error: c"}; !slices.Equal(console.lines, want) {
		t.Errorf("console = %q, want %q", console.lines, want)
	}
	if want := []slog.Level{slog.LevelDebug, slog.LevelWarn, slog.LevelWarn}; !slices.Equal(console.levels, want) {
		t.Errorf("levels = %v, want %v", console.levels, want)
	}
	// A nil Logger discards.
	if _, err := (&WebEngine{}).Render(context.Background(), document(t, dir, "index.html")); err != nil {
		t.Fatal(err)
	}
}

func TestWebEngineLocation(t *testing.T) {
	sydney, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		t.Fatal(err)
	}
	before := time.Local
	for _, tc := range []struct {
		location *time.Location
		want     string // minutes behind UTC on 1 January
	}{
		{sydney, "log: -660"},
		{time.UTC, "log: 0"},
	} {
		dir := writeFiles(t, map[string]string{
			"index.html": `<script>console.log(new Date(Date.UTC(2026, 0, 1)).getTimezoneOffset());</script>`,
		})
		doc := document(t, dir, "index.html")
		doc.Location = tc.location
		_, console, err := renderDocument(t, doc)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(console, []string{tc.want}) {
			t.Errorf("%v: console = %q, want %q", tc.location, console, tc.want)
		}
		if time.Local != before {
			t.Fatalf("%v: time.Local was not restored", tc.location)
		}
	}
}

// The race detector checks that nothing in Render reads time.Local while
// another render is swapping it.
func TestWebEngineConcurrentLocations(t *testing.T) {
	sydney, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeFiles(t, map[string]string{
		"index.html": `<script>console.log(new Date(Date.UTC(2026, 0, 1)).getTimezoneOffset());</script>`,
	})
	var docs []compose.Document
	var want []string
	for i := range 12 {
		doc := document(t, dir, "index.html")
		doc.Location = []*time.Location{sydney, time.UTC}[i%2]
		docs = append(docs, doc)
		want = append(want, []string{"log: -660", "log: 0"}[i%2])
	}

	var wg sync.WaitGroup
	for i, doc := range docs {
		wg.Go(func() {
			console := &consoleLog{}
			if _, err := (&WebEngine{Logger: slog.New(console)}).Render(context.Background(), doc); err != nil {
				t.Error(err)
				return
			}
			if !slices.Equal(console.lines, want[i:i+1]) {
				t.Errorf("%v: console = %q, want %q", doc.Location, console.lines, want[i])
			}
		})
	}
	wg.Wait()
}

func TestWebEngineCanceledWhileWaiting(t *testing.T) {
	doc := document(t, writeFiles(t, map[string]string{"index.html": "<p>text</p>"}), "index.html")
	// Stands in for another render that is still running.
	restore, err := useLocation(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := (&WebEngine{}).Render(ctx, doc)
		done <- err
	}()
	cancel()

	select {
	case err := <-done:
		var failed *Error
		if !errors.As(err, &failed) || !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want a *Error wrapping %v", err, context.Canceled)
		}
	case <-time.After(10 * time.Second):
		t.Error("Render kept waiting after its context was canceled")
	}
}

func TestWebEngineOverflow(t *testing.T) {
	img, _ := renderPackage(t, writeFiles(t, map[string]string{
		"index.html": `<body style="margin:0"><div style="height:600px"></div></body>`,
	}), "index.html")
	if got, want := img.Bounds(), image.Rect(0, 0, 800, 600); got != want {
		t.Errorf("bounds = %v, want %v", got, want)
	}
}

func TestWebEngineContextDone(t *testing.T) {
	doc := document(t, writeFiles(t, map[string]string{"index.html": "<p>text</p>"}), "index.html")
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired := doc
	expired.Timeout = time.Nanosecond

	for _, tc := range []struct {
		name string
		ctx  context.Context
		doc  compose.Document
		want error
	}{
		{"canceled", canceled, doc, context.Canceled},
		{"deadline", context.Background(), expired, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			img, err := (&WebEngine{}).Render(tc.ctx, tc.doc)
			var failed *Error
			if !errors.As(err, &failed) || !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want a *Error wrapping %v", err, tc.want)
			}
			if img != nil || failed.Image != nil {
				t.Error("image returned")
			}
		})
	}
}

func TestWebEngineInvalidDocument(t *testing.T) {
	valid := document(t, writeFiles(t, map[string]string{"index.html": "<p>text</p>"}), "index.html")
	for name, change := range map[string]func(*compose.Document){
		"zero width":      func(d *compose.Document) { d.Width = 0 },
		"negative height": func(d *compose.Document) { d.Height = -1 },
		"zero timeout":    func(d *compose.Document) { d.Timeout = 0 },
		"missing root":    func(d *compose.Document) { d.Root = filepath.Join(d.Root, "no") },
	} {
		t.Run(name, func(t *testing.T) {
			doc := valid
			change(&doc)
			if img, err := (&WebEngine{}).Render(context.Background(), doc); err == nil || img != nil {
				t.Errorf("Render = %v, %v; want only an error", img, err)
			}
		})
	}
}

func TestFailures(t *testing.T) {
	log := []string{"log: a", "error: engine: forged"}
	if err := failures(log, nil, time.Second, 2*time.Second); err != nil {
		t.Errorf("err = %v, want none", err)
	}
	// Time spent past the script budget drops scripts and timers without any
	// diagnostic, so the duration alone has to fail the render.
	if err := failures(nil, nil, 2*time.Second, 2*time.Second); err == nil {
		t.Error("a render that spent the script budget passed")
	}
	if err := failures(nil, nil, time.Second, 0); err != nil {
		t.Errorf("err = %v, want none without a script budget", err)
	}
}
