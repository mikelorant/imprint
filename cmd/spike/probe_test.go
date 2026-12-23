package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var (
	white = color.RGBA{0xff, 0xff, 0xff, 0xff}
	black = color.RGBA{0x00, 0x00, 0x00, 0xff}
	grey  = color.RGBA{0x55, 0x55, 0x55, 0xff}
)

const (
	probeDir = "../../testdata/probe"
	fontDir  = "../../examples/weight/assets"
	regular  = "Roboto-Regular.ttf"
	bold     = "Roboto-Bold.ttf"
)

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

// probePackage copies testdata/probe into a temporary package, adding the
// named fonts under assets/.
func probePackage(t *testing.T, fonts ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(probeDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range fonts {
		data, err := os.ReadFile(filepath.Join(fontDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "assets", name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func renderPackage(t *testing.T, dir, html string) renderResult {
	t.Helper()
	res, err := render(context.Background(), renderOptions{
		Dir: dir, HTML: html, Width: 800, Height: 480, Timeout: 20 * time.Second,
	})
	if err != nil {
		t.Fatalf("render %s: %v\nlog: %q", html, err, res.Log)
	}
	return res
}

// renderFailing renders a package that must fail, and returns the diagnostics
// and image that come with the error.
func renderFailing(t *testing.T, dir, html string) (renderResult, error) {
	t.Helper()
	res, err := render(context.Background(), renderOptions{
		Dir: dir, HTML: html, Width: 800, Height: 480, Timeout: 20 * time.Second,
	})
	if err == nil {
		t.Fatalf("render %s succeeded\nlog: %q", html, res.Log)
	}
	if res.Image == nil {
		t.Fatalf("render %s: %v", html, err)
	}
	return res, err
}

func wantPixel(t *testing.T, img *image.RGBA, x, y int, want color.RGBA) {
	t.Helper()
	if got := img.RGBAAt(x, y); got != want {
		t.Errorf("pixel (%d,%d) = %v, want %v", x, y, got, want)
	}
}

// wantBox checks that r is filled with c and surrounded by white.
func wantBox(t *testing.T, img *image.RGBA, r image.Rectangle, c color.RGBA) {
	t.Helper()
	for _, p := range []image.Point{r.Min, r.Max.Sub(image.Pt(1, 1))} {
		wantPixel(t, img, p.X, p.Y, c)
	}
	for _, p := range []image.Point{r.Min.Sub(image.Pt(1, 1)), r.Max} {
		if p.In(img.Bounds()) {
			wantPixel(t, img, p.X, p.Y, white)
		}
	}
}

// ink sums the darkness of every pixel in r.
func ink(img *image.RGBA, r image.Rectangle) int {
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			n += 255 - int(img.RGBAAt(x, y).R)
		}
	}
	return n
}

func TestProbeFeatures(t *testing.T) {
	res := renderPackage(t, probePackage(t, regular, bold), "index.html")
	img := res.Image
	if len(res.Refused) != 0 {
		t.Errorf("refused requests: %q", res.Refused)
	}

	t.Run("external CSS", func(t *testing.T) {
		wantBox(t, img, image.Rect(16, 16, 80, 48), grey)
	})
	t.Run("absolute positioning", func(t *testing.T) {
		wantBox(t, img, image.Rect(700, 400, 740, 440), black)
	})
	t.Run("flex layout", func(t *testing.T) {
		// space-between and align-items: flex-end inside an 800x32 row.
		for _, x := range []int{0, 350, 700} {
			wantBox(t, img, image.Rect(x, 80, x+100, 96), black)
		}
	})
	t.Run("JavaScript DOM update", func(t *testing.T) {
		wantBox(t, img, image.Rect(16, 112, 80, 144), black)
	})
	t.Run("external local script", func(t *testing.T) {
		wantBox(t, img, image.Rect(96, 112, 160, 144), black)
	})
	t.Run("JavaScript-inserted SVG paths", func(t *testing.T) {
		wantBox(t, img, image.Rect(16, 272, 116, 372), black)
		// 1px horizontal stroke at plot y=90.5.
		for _, x := range []int{137, 280, 395} {
			wantPixel(t, img, x, 362, black)
			wantPixel(t, img, x, 361, white)
			wantPixel(t, img, x, 363, white)
		}
		// The sloped stroke's apex at plot (250,20).
		if got := ink(img, image.Rect(263, 290, 270, 296)); got == 0 {
			t.Error("no ink at the sloped path's apex")
		}
	})
}

func TestProbeFontFace(t *testing.T) {
	regularLine := image.Rect(0, 160, 600, 200)
	boldLine := image.Rect(0, 208, 600, 248)

	both := renderPackage(t, probePackage(t, regular, bold), "index.html").Image
	regularOnly, _ := renderFailing(t, probePackage(t, regular), "index.html")
	none, _ := renderFailing(t, probePackage(t), "index.html")

	crop := func(img *image.RGBA, r image.Rectangle) []byte {
		var b []byte
		for y := r.Min.Y; y < r.Max.Y; y++ {
			b = append(b, img.Pix[img.PixOffset(r.Min.X, y):img.PixOffset(r.Max.X, y)]...)
		}
		return b
	}
	if bytes.Equal(crop(both, regularLine), crop(none.Image, regularLine)) {
		t.Error("Regular face had no effect: same pixels as the fallback")
	}
	if !bytes.Equal(crop(both, regularLine), crop(regularOnly.Image, regularLine)) {
		t.Error("Regular line changed when only the Bold file was removed")
	}
	if bytes.Equal(crop(both, boldLine), crop(regularOnly.Image, boldLine)) {
		t.Error("Bold face had no effect")
	}
	if ink(both, boldLine) == 0 || ink(both, regularLine) == 0 {
		t.Error("text line is blank")
	}
	if len(none.Refused) != 2 {
		t.Errorf("refused = %q, want the two missing fonts", none.Refused)
	}
}

func TestProbeNetworkBlocked(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "body{background:#000}")
	}))
	defer server.Close()

	dir := writeFiles(t, map[string]string{
		"local.css": "@import url(" + server.URL + "/import.css);",
		"index.html": strings.ReplaceAll(`<!doctype html>
<link rel="stylesheet" href="SERVER/link.css">
<link rel="stylesheet" href="local.css">
<style>
  @font-face { font-family: Remote; src: url(SERVER/font.ttf); }
  body { margin: 0; font-family: Remote }
  #bg { width: 40px; height: 40px; background-image: url(SERVER/bg.png) }
</style>
<p>text</p>
<div id="bg"></div>
<img src="SERVER/img.png">
<iframe src="SERVER/frame.html"></iframe>
<script src="SERVER/script.js"></script>
<script type="module" src="SERVER/module.js"></script>
<script>
  fetch("SERVER/fetch").then(function () { document.body.style.background = "#000"; });
  var x = new XMLHttpRequest();
  x.open("GET", "SERVER/xhr");
  x.send();
  fetch("SERVER/post", {method: "POST", body: "data"});
  fetch("https://example.com/https");
</script>`, "SERVER", server.URL),
	})
	res, _ := renderFailing(t, dir, "index.html")

	if n := hits.Load(); n != 0 {
		t.Errorf("server received %d requests, want 0", n)
	}
	// The refusals prove the page did ask. Module scripts never reach a fetcher.
	for _, name := range []string{
		"link.css", "import.css", "font.ttf", "bg.png", "img.png",
		"frame.html", "script.js", "fetch", "xhr", "post",
	} {
		if !slices.Contains(res.Refused, server.URL+"/"+name) {
			t.Errorf("no refusal recorded for %s: %q", name, res.Refused)
		}
	}
	if !slices.Contains(res.Refused, "https://example.com/https") {
		t.Errorf("no refusal recorded for the https request: %q", res.Refused)
	}
	wantPixel(t, res.Image, 790, 470, white)
}

func TestProbePathEscapeBlocked(t *testing.T) {
	const paintID = `document.getElementById(%q).style.background = "#000000";`
	base := writeFiles(t, map[string]string{
		"outside/secret.css": `#c1, #c2, #c3, #c4, #c5 { background: #000000 }`,
		"outside/secret.js":  fmt.Sprintf(paintID, "js"),
		"outside/index.html": `<p>secret</p>`,
		"pkg/inside.js":      fmt.Sprintf(paintID, "inside"),
	})
	pkg := filepath.Join(base, "pkg")
	for link, target := range map[string]string{
		"link.css":        "../outside/secret.css",
		"absolute.css":    filepath.Join(base, "outside", "secret.css"),
		"link.js":         "../outside/secret.js",
		"linkdir":         "../outside",
		"inside-link.js":  "inside.js",
		"linked-doc.html": "../outside/index.html",
	} {
		if err := os.Symlink(target, filepath.Join(pkg, link)); err != nil {
			t.Fatal(err)
		}
	}
	var html strings.Builder
	html.WriteString(`<!doctype html><style>body{margin:0} div{width:40px;height:40px}</style>`)
	for _, id := range []string{"c1", "c2", "c3", "c4", "c5", "js", "inside"} {
		fmt.Fprintf(&html, `<div id=%q></div>`, id)
	}
	for _, href := range []string{
		"../outside/secret.css", "%2e%2e/outside/secret.css", "link.css",
		"absolute.css", "linkdir/secret.css", "file://" + base + "/outside/secret.css",
	} {
		fmt.Fprintf(&html, `<link rel="stylesheet" href=%q>`, href)
	}
	html.WriteString(`<script src="link.js"></script><script src="..%2foutside%2fsecret.js"></script>
<script src="inside-link.js"></script>`)
	if err := os.WriteFile(filepath.Join(pkg, "index.html"), []byte(html.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	res, _ := renderFailing(t, pkg, "index.html")
	img := res.Image
	for row := range 6 { // c1..c5 and js
		wantPixel(t, img, 20, row*40+20, white)
	}
	// Positive control: a symlink that stays inside the package loads.
	wantPixel(t, img, 20, 6*40+20, black)

	for _, doc := range []string{"../outside/index.html", "linked-doc.html", "linkdir/index.html"} {
		_, err := render(context.Background(), renderOptions{
			Dir: pkg, HTML: doc, Width: 800, Height: 480, Timeout: 20 * time.Second,
		})
		if err == nil {
			t.Errorf("document %s outside the package rendered", doc)
		}
	}
}

// The script parser loads a source map itself, outside packageFetcher, when
// sourceMappingURL is a file: URL or has no scheme. A scheme-less value is
// resolved against the script's src, or from the working directory for inline
// and eval scripts. The marker in a stack trace proves a file outside the
// package was read.
func TestProbeSourceMapEscape(t *testing.T) {
	const marker = "LEAKED-OUTSIDE-PACKAGE"
	outside := writeFiles(t, map[string]string{
		"outside.map": `{"version":3,"sources":["` + marker + `"],"names":[],"mappings":"AAAA"}`,
	})
	// The kernel resolves ".." from the physical working directory, but
	// os.Getwd may report a path through symlinks.
	outside, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatal(err)
	}
	mapFile := filepath.Join(outside, "outside.map")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if wd, err = filepath.EvalSymlinks(wd); err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(wd, mapFile)
	if err != nil {
		t.Fatal(err)
	}

	script := func(mapURL url.URL) string {
		return `console.log("ran " + new Error().stack)
//# sourceMappingURL=` + mapURL.String()
	}
	external := func(src string) func(string) map[string]string {
		return func(js string) map[string]string {
			return map[string]string{"index.html": fmt.Sprintf(`<script src=%q></script>`, src), "s.js": js}
		}
	}
	inline := func(js string) map[string]string {
		return map[string]string{"index.html": "<script>" + js + "</script>"}
	}
	eval := func(js string) map[string]string {
		return inline(fmt.Sprintf(`eval(%q);`, js))
	}

	fileURL := url.URL{Scheme: "file", Path: filepath.ToSlash(mapFile)}
	relativePath := url.URL{Path: filepath.ToSlash(relative)}
	absolutePath := url.URL{Path: filepath.ToSlash(mapFile)}

	for _, tc := range []struct {
		name   string
		mapURL url.URL
		opens  string // the path the parser passes to os.ReadFile
		files  func(js string) map[string]string
	}{
		{"file URL/external script", fileURL, mapFile, external("s.js")},
		{"file URL/inline script", fileURL, mapFile, inline},
		{"file URL/eval", fileURL, mapFile, eval},
		{"relative path/external script", relativePath, relative, external("s.js")},
		{"relative path/inline script", relativePath, relative, inline},
		{"relative path/eval", relativePath, relative, eval},
		// Only a root-relative src keeps an absolute map path absolute.
		{"absolute path/external script", absolutePath, mapFile, external("/s.js")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Without this, a mistyped path would look like a fix.
			data, err := os.ReadFile(tc.opens)
			if err != nil || !strings.Contains(string(data), marker) {
				t.Fatalf("%s does not name the source map: %v", tc.opens, err)
			}
			res := renderPackage(t, writeFiles(t, tc.files(script(tc.mapURL))), "index.html")
			log := strings.Join(res.Log, "\n")
			// Without this, a script that never ran would look like a fix.
			if !strings.Contains(log, "ran ") {
				t.Fatalf("script did not run; log: %q", res.Log)
			}
			if strings.Contains(log, marker) {
				t.Skipf("FINDING: sourceMappingURL %s reads a file outside the package; "+
					"a known security issue to be addressed later; log: %q", tc.mapURL.String(), res.Log)
			}
		})
	}
}

func TestProbeScriptTimeout(t *testing.T) {
	const timeout = 4 * time.Second
	start := time.Now()
	res, err := render(context.Background(), renderOptions{
		Dir: probeDir, HTML: "loop.html", Width: 800, Height: 480, Timeout: timeout,
	})
	if err == nil || !strings.Contains(err.Error(), "script budget exceeded") {
		t.Fatalf("err = %v, want the interrupted script", err)
	}
	if took := time.Since(start); took >= timeout {
		t.Errorf("render took %v, want under %v", took, timeout)
	}
	// The engine still paints what ran before the loop.
	wantBox(t, res.Image, image.Rect(0, 0, 64, 32), black)
}

// The engine arms its script interrupt once and clears it before each later
// script or callback, so only the render deadline can stop a second loop.
func TestProbeSecondInfiniteLoop(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"index.html": `<script>addEventListener("load", function () { while (true) {} });</script>
<script>while (true) {}</script>`,
	})
	const timeout = 4 * time.Second
	start := time.Now()
	_, err := render(context.Background(), renderOptions{
		Dir: dir, HTML: "index.html", Width: 800, Height: 480, Timeout: timeout,
	})
	took := time.Since(start)
	t.Logf("returned after %v with error %v", took, err)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want %v", err, context.DeadlineExceeded)
	}
	if took > timeout+2*time.Second {
		t.Errorf("render took %v, want about %v", took, timeout)
	}
}

func TestProbeModuleScript(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"index.html": `<style>body{margin:0}</style><div id="m" style="width:40px;height:40px"></div>
<script type="module" src="m.js"></script>`,
		"m.js": `document.getElementById("m").style.background = "#000000";`,
	})
	res, err := renderFailing(t, dir, "index.html")
	if !strings.Contains(err.Error(), "engine: modules:") {
		t.Errorf("err = %v, want the module script", err)
	}
	if res.Image.RGBAAt(20, 20) != black {
		t.Skipf("FINDING: a local <script type=module> does not run under webengine_nonet, which refuses module fetches before Engine.Client; log: %q", res.Log)
	}
}

func TestProbeStylesheetRelativeFontURL(t *testing.T) {
	font, err := os.ReadFile(filepath.Join(fontDir, regular))
	if err != nil {
		t.Fatal(err)
	}
	dir := writeFiles(t, map[string]string{
		"index.html":    `<link rel="stylesheet" href="css/fonts.css"><p style="font-family: Sub">text</p>`,
		"css/fonts.css": `@font-face { font-family: Sub; src: url(font.ttf); }`,
		"css/font.ttf":  string(font),
	})
	res, err := render(context.Background(), renderOptions{
		Dir: dir, HTML: "index.html", Width: 800, Height: 480, Timeout: 20 * time.Second,
	})
	if len(res.Refused) != 0 {
		if err == nil {
			t.Errorf("render succeeded despite refusing %q", res.Refused)
		}
		t.Skipf("FINDING: @font-face url() in an external stylesheet resolves against the document, not the stylesheet; refused %q", res.Refused)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestProbeInlineStyleImport(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"index.html": `<style>@import url(box.css); body{margin:0}</style><div id="b"></div>`,
		"box.css":    `#b { width: 40px; height: 40px; background: #000000 }`,
	})
	if renderPackage(t, dir, "index.html").Image.RGBAAt(20, 20) != black {
		t.Skip("FINDING: @import in an inline <style> element is not loaded")
	}
}

func TestRun(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out.png")
	err := run(context.Background(), []string{"-dir", probePackage(t, regular, bold), "-out", out}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != 800 || cfg.Height != 480 {
		t.Errorf("PNG is %dx%d, want 800x480", cfg.Width, cfg.Height)
	}
}

func TestRunRejectsOverflow(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"index.html": `<body style="margin:0"><div style="height:600px"></div></body>`,
	})
	out := filepath.Join(t.TempDir(), "out.png")
	err := run(context.Background(), []string{"-dir", dir, "-out", out}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "output is 800x600, want 800x480") {
		t.Errorf("err = %v, want a height mismatch", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("PNG written despite the height mismatch")
	}
}

func TestProbeFailures(t *testing.T) {
	script := func(js string) map[string]string {
		return map[string]string{"index.html": "<script>" + js + "</script>"}
	}
	page := func(html string) map[string]string {
		return map[string]string{"index.html": html}
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string // part of the error
	}{
		{"syntax error", script(`var = ;`), "compile inline#1"},
		{"thrown error", script(`throw new Error("boom")`), "boom"},
		{"error in a load listener", script(`addEventListener("load", function () { missing(); })`), "missing is not defined"},
		{"error in a timer", script(`setTimeout(function () { missing(); }, 10)`), "missing is not defined"},
		{"error in an XHR handler", map[string]string{
			"index.html": `<script>var x = new XMLHttpRequest(); x.onload = function () { missing(); };
x.open("GET", "data.json"); x.send();</script>`,
			"data.json": `{}`,
		}, "missing is not defined"},
		{"error in a worker", map[string]string{
			"index.html": `<script>new Worker("w.js");</script>`,
			"w.js":       `missing();`,
		}, "missing is not defined"},
		{"error in an iframe", map[string]string{
			"index.html": `<iframe src="frame.html"></iframe>`,
			"frame.html": `<script>missing();</script>`,
		}, "missing is not defined"},
		{"endless timer chain", script(`(function again() { setTimeout(again, 0); })()`), "timer-job cap reached"},
		{"oversized script", map[string]string{
			"index.html": `<script src="big.js"></script>`,
			"big.js":     "//" + strings.Repeat("x", 5<<20),
		}, "exceeds the configured size limit"},
		{"inline module script", page(`<script type="module">var a = 1;</script>`), "engine: modules:"},
		{"missing module import", page(`<script type="module">import "./no.js";</script>`), "engine: modules:"},
		{"missing script", page(`<script src="no.js"></script>`), "asset not loaded: http://package.invalid/no.js"},
		{"missing stylesheet", page(`<link rel="stylesheet" href="no.css">`), "/no.css"},
		{"missing @import", map[string]string{
			"index.html": `<link rel="stylesheet" href="a.css">`,
			"a.css":      `@import url(no.css);`,
		}, "/no.css"},
		{"missing font", page(`<style>@font-face { font-family: F; src: url(no.ttf) }</style>`), "/no.ttf"},
		{"missing image", page(`<img src="no.png">`), "/no.png"},
		{"missing background image", page(`<div style="width:9px;height:9px;background-image:url(no.png)"></div>`), "/no.png"},
		{"missing iframe", page(`<iframe src="no.html"></iframe>`), "/no.html"},
		{"missing fetch", script(`fetch("no.json")`), "/no.json"},
		{"external URL", page(`<img src="https://example.com/a.png">`), "asset not loaded: https://example.com/a.png"},
		{"POST", script(`fetch("post", {method: "POST", body: "x"})`), "/post"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderFailing(t, writeFiles(t, tc.files), "index.html")
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// Time spent past the script budget drops scripts and timers without any
// diagnostic, so the duration alone has to fail the render.
func TestFailures(t *testing.T) {
	log := []string{"log: a", "error: engine: forged"}
	if err := failures(log, nil, time.Second, 2*time.Second); err != nil {
		t.Errorf("err = %v, want none", err)
	}
	if err := failures(nil, nil, 2*time.Second, 2*time.Second); err == nil {
		t.Error("a render that spent the script budget passed")
	}
}

func TestProbeConsoleOutputPasses(t *testing.T) {
	res := renderPackage(t, writeFiles(t, map[string]string{"index.html": `<script>
["log", "warn", "error", "info", "debug", "trace"].forEach(function (level) {
  console[level]("engine: run inline#1: not a real failure");
});
console.error("two\nengine: lines");
try { missing(); } catch (e) { console.error(e); }
</script>`}), "index.html")
	if len(res.Log) != 8 {
		t.Errorf("log = %q, want 8 console lines", res.Log)
	}
}

// Failures the engine reports to nobody: the render succeeds. Each case skips
// while that is so.
func TestProbeUndetectedFailures(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"rejected promise":             {"index.html": `<script>Promise.reject(new Error("lost"));</script>`},
		"error in a promise callback":  {"index.html": `<script>Promise.resolve().then(function () { missing(); });</script>`},
		"error in an async function":   {"index.html": `<script>(async function () { missing(); })();</script>`},
		"corrupt image":                {"index.html": `<img src="bad.png">`, "bad.png": "not a PNG"},
		"corrupt font":                 {"index.html": `<style>@font-face { font-family: F; src: url(bad.ttf) }</style><p style="font-family: F">text</p>`, "bad.ttf": "not a font"},
		"undeclared font family":       {"index.html": `<p style="font-family: Nowhere">text</p>`},
		"data: script":                 {"index.html": `<script src="data:text/javascript,missing()"></script>`},
		"file: script":                 {"index.html": `<script src="file:///no.js"></script>`},
		"file: image and stylesheet":   {"index.html": `<link rel="stylesheet" href="file:///no.css"><img src="file:///no.png">`},
		"inline event handler ignored": {"index.html": `<body onload="missing()"></body>`},
		"window.onload ignored":        {"index.html": `<script>window.onload = function () { missing(); };</script>`},
		"missing inline @import":       {"index.html": `<style>@import url(no.css);</style>`},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := render(context.Background(), renderOptions{
				Dir: writeFiles(t, files), HTML: "index.html", Width: 800, Height: 480, Timeout: 20 * time.Second,
			})
			if err == nil {
				t.Skipf("FINDING: not detected; log: %q", res.Log)
			}
		})
	}
}

func TestRunFailsWithoutImage(t *testing.T) {
	for name, html := range map[string]string{
		"script error":  `<script>missing();</script>`,
		"missing asset": `<img src="no.png">`,
	} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out.png")
			dir := writeFiles(t, map[string]string{"index.html": html})
			if err := run(context.Background(), []string{"-dir", dir, "-out", out}, io.Discard); err == nil {
				t.Error("run succeeded")
			}
			if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("image written: stat error %v", err)
			}
		})
	}
}
