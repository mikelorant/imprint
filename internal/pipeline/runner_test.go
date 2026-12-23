package pipeline_test

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mikelorant/imprint/internal/pipeline"
)

func repoPath(t *testing.T, rel string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Join(filepath.Dir(thisFile), "..", "..", rel)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func copyRepoFile(t *testing.T, srcRel, dst string) {
	t.Helper()
	data, err := os.ReadFile(repoPath(t, srcRel))
	if err != nil {
		t.Fatalf("read %s: %v", srcRel, err)
	}
	writeFile(t, dst, string(data))
}

const minimalYAML = `version: 1
name: test-weight
source:
  type: file
  path: fixtures/withings-measures.json
transform:
  type: jq
  file: transform.jq
render:
  type: html
  backend: webengine
  template: index.html
  width: 64
  height: 48
  timeout: 10s
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
`

// newTestPackage creates a small self-contained package using the real
// examples/weight transform.jq, index.html and withings-measures.json fixture.
func newTestPackage(t *testing.T, yamlBody string) string {
	t.Helper()
	dir := t.TempDir()
	copyRepoFile(t, "examples/weight/transform.jq", filepath.Join(dir, "transform.jq"))
	copyRepoFile(t, "examples/weight/index.html", filepath.Join(dir, "index.html"))
	copyRepoFile(t, "examples/weight/fixtures/withings-measures.json", filepath.Join(dir, "fixtures/withings-measures.json"))
	writeFile(t, filepath.Join(dir, "style.css"), "html, body { margin: 0; padding: 0; width: 64px; height: 48px; background: #fff; }\n")
	writeFile(t, filepath.Join(dir, "chart.js"), "document.getElementById('chart').setAttribute('data-n', String(window.data.readings.length));\n")
	if yamlBody == "" {
		yamlBody = minimalYAML
	}
	writeFile(t, filepath.Join(dir, "pipeline.yaml"), yamlBody)
	return dir
}

func assertStage(t *testing.T, err error, wantStage string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got nil error, want stage %q", wantStage)
	}
	var stageErr *pipeline.StageError
	if !errors.As(err, &stageErr) {
		t.Fatalf("error %v is not a *pipeline.StageError", err)
	}
	if stageErr.Stage != wantStage {
		t.Fatalf("stage = %q, want %q (err: %v)", stageErr.Stage, wantStage, err)
	}
}

func mapEnv(values map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := values[k]
		return v, ok
	}
}

func TestResolveLocation(t *testing.T) {
	loc, err := pipeline.ResolveLocation(nil)
	if err != nil || loc != time.Local {
		t.Fatalf("nil lookup = (%v, %v), want (time.Local, nil)", loc, err)
	}
	loc, err = pipeline.ResolveLocation(mapEnv(map[string]string{}))
	if err != nil || loc != time.Local {
		t.Fatalf("unset TZ = (%v, %v), want (time.Local, nil)", loc, err)
	}
	loc, err = pipeline.ResolveLocation(mapEnv(map[string]string{"TZ": ""}))
	if err != nil || loc != time.UTC {
		t.Fatalf("empty TZ = (%v, %v), want (UTC, nil)", loc, err)
	}
	loc, err = pipeline.ResolveLocation(mapEnv(map[string]string{"TZ": "Australia/Sydney"}))
	if err != nil || loc.String() != "Australia/Sydney" {
		t.Fatalf("Australia/Sydney = (%v, %v)", loc, err)
	}
	loc, err = pipeline.ResolveLocation(mapEnv(map[string]string{"TZ": ":UTC"}))
	if err != nil || loc.String() != "UTC" {
		t.Fatalf(":UTC = (%v, %v)", loc, err)
	}
	if _, err := pipeline.ResolveLocation(mapEnv(map[string]string{"TZ": "No/Such_Zone"})); err == nil {
		t.Fatal("invalid TZ unexpectedly succeeded")
	}
}

func TestValidate(t *testing.T) {
	yamlWithUnsetEnv := `version: 1
name: env-deferred
source:
  type: file
  path: ${UNSET_SRC}
transform:
  type: jq
  file: transform.jq
render:
  type: html
  backend: webengine
  template: index.html
  width: 64
  height: 48
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
destination:
  type: http
  url: ${UNSET_WEBHOOK_URL}
`
	dir := newTestPackage(t, yamlWithUnsetEnv)
	if err := pipeline.Validate(context.Background(), dir); err != nil {
		t.Fatalf("Validate with unset vars failed: %v", err)
	}

	// Bad config version.
	badCfg := newTestPackage(t, strings.Replace(minimalYAML, "version: 1", "version: 2", 1))
	assertStage(t, pipeline.Validate(context.Background(), badCfg), pipeline.StageConfig)

	// Bad jq program.
	badJQ := newTestPackage(t, strings.Replace(minimalYAML, "file: transform.jq", "expr: \"if then\"", 1))
	assertStage(t, pipeline.Validate(context.Background(), badJQ), pipeline.StageTransform)

	// Bad template syntax.
	badTmpl := newTestPackage(t, minimalYAML)
	writeFile(t, filepath.Join(badTmpl, "index.html"), "{{ .Data")
	assertStage(t, pipeline.Validate(context.Background(), badTmpl), pipeline.StageCompose)

	// Invalid palette is caught during config validation (StageConfig calls GreyPalette).
	badPalette := newTestPackage(t, strings.Replace(minimalYAML, `["#ffffff", "#aaaaaa", "#555555", "#000000"]`, `["#ff0000", "#aaaaaa", "#555555", "#000000"]`, 1))
	assertStage(t, pipeline.Validate(context.Background(), badPalette), pipeline.StageConfig)

	// Symlink escaping package root.
	outside := filepath.Join(t.TempDir(), "secret.jq")
	writeFile(t, outside, ".")
	symlinkPkg := newTestPackage(t, minimalYAML)
	_ = os.Remove(filepath.Join(symlinkPkg, "transform.jq"))
	if err := os.Symlink(outside, filepath.Join(symlinkPkg, "transform.jq")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	assertStage(t, pipeline.Validate(context.Background(), symlinkPkg), pipeline.StageTransform)
}

func TestFetchSourcesAndFixtureOverride(t *testing.T) {
	// File source with deferred env expansion and unset destination URL.
	envFileYAML := strings.Replace(minimalYAML, "path: fixtures/withings-measures.json", "path: ${INPUT_PATH}", 1) + `destination:
  type: http
  url: ${UNSET_DEST_URL}
`
	dir := newTestPackage(t, envFileYAML)
	_, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: dir,
		EnvLookup:  mapEnv(map[string]string{}),
	})
	assertStage(t, err, pipeline.StageAcquire)

	raw, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: dir,
		EnvLookup:  mapEnv(map[string]string{"INPUT_PATH": "fixtures/withings-measures.json"}),
	})
	if err != nil {
		t.Fatalf("Fetch with INPUT_PATH failed: %v", err)
	}
	if !bytes.Contains(raw, []byte("measuregrps")) {
		t.Fatalf("unexpected raw bytes: %q", raw)
	}

	// Fixture override ignores broken/unset source and destination env vars.
	raw, err = pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir:  dir,
		FixturePath: "fixtures/withings-measures.json",
		EnvLookup:   mapEnv(map[string]string{}),
	})
	if err != nil {
		t.Fatalf("Fetch with package-relative fixture failed: %v", err)
	}
	if !bytes.Contains(raw, []byte("measuregrps")) {
		t.Fatalf("unexpected fixture bytes: %q", raw)
	}

	outsideFixture := filepath.Join(t.TempDir(), "ext.json")
	writeFile(t, outsideFixture, `{"external":true}`)
	raw, err = pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir:  dir,
		FixturePath: outsideFixture,
		EnvLookup:   mapEnv(map[string]string{}),
	})
	if err != nil {
		t.Fatalf("Fetch with outside fixture failed: %v", err)
	}
	if string(raw) != `{"external":true}` {
		t.Fatalf("got %q, want external JSON", raw)
	}

	// Stdin source.
	stdinYAML := strings.Replace(minimalYAML, "type: file\n  path: fixtures/withings-measures.json", "type: stdin", 1)
	stdinPkg := newTestPackage(t, stdinYAML)
	raw, err = pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: stdinPkg,
		Stdin:      strings.NewReader(`{"from":"stdin"}`),
	})
	if err != nil || string(raw) != `{"from":"stdin"}` {
		t.Fatalf("stdin Fetch = (%q, %v)", raw, err)
	}

	// Exec source with env expansion.
	execYAML := strings.Replace(minimalYAML,
		"type: file\n  path: fixtures/withings-measures.json",
		"type: exec\n  command: /bin/sh\n  args: [\"-c\", \"printf '%s' \\\"$1\\\"\", \"--\", \"${EXEC_PAYLOAD}\"]",
		1)
	execPkg := newTestPackage(t, execYAML)
	raw, err = pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: execPkg,
		EnvLookup:  mapEnv(map[string]string{"EXEC_PAYLOAD": `{"from":"exec"}`}),
	})
	if err != nil || string(raw) != `{"from":"exec"}` {
		t.Fatalf("exec Fetch = (%q, %v)", raw, err)
	}
}

func TestTransformErrors(t *testing.T) {
	dir := newTestPackage(t, minimalYAML)

	// Valid transform using examples/weight/transform.jq.
	val, err := pipeline.Transform(context.Background(), pipeline.Options{PackageDir: dir})
	if err != nil {
		t.Fatalf("Transform failed: %v", err)
	}
	obj, ok := val.(map[string]any)
	if !ok || obj["title"] != "WEIGHT" {
		t.Fatalf("unexpected transform result: %#v", val)
	}

	cases := []struct {
		name  string
		yaml  string
		input string
	}{
		{name: "malformed JSON", yaml: minimalYAML, input: "{bad"},
		{name: "trailing JSON", yaml: minimalYAML, input: `{"a":1}{"b":2}`},
		{
			name:  "zero jq values",
			yaml:  strings.Replace(minimalYAML, "file: transform.jq", "expr: empty", 1),
			input: `{}`,
		},
		{
			name:  "multiple jq values",
			yaml:  strings.Replace(minimalYAML, "file: transform.jq", "expr: \"1, 2\"", 1),
			input: `{}`,
		},
		{
			name:  "non-finite number",
			yaml:  strings.Replace(minimalYAML, "file: transform.jq", "expr: \"0 / 0\"", 1),
			input: `{}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkg := newTestPackage(t, tc.yaml)
			writeFile(t, filepath.Join(pkg, "fixtures/withings-measures.json"), tc.input)
			_, err := pipeline.Transform(context.Background(), pipeline.Options{PackageDir: pkg})
			assertStage(t, err, pipeline.StageTransform)
		})
	}

	// Identity transform.
	idPkg := newTestPackage(t, strings.Replace(minimalYAML, "transform:\n  type: jq\n  file: transform.jq", "transform:\n  type: identity", 1))
	writeFile(t, filepath.Join(idPkg, "fixtures/withings-measures.json"), `{"ok":true}`)
	got, err := pipeline.Transform(context.Background(), pipeline.Options{PackageDir: idPkg})
	if err != nil {
		t.Fatalf("identity Transform failed: %v", err)
	}
	if got.(map[string]any)["ok"] != true {
		t.Fatalf("unexpected identity output: %#v", got)
	}
}

func TestTextTransform(t *testing.T) {
	textYAML := strings.Replace(minimalYAML, "transform:\n  type: jq\n  file: transform.jq", "transform:\n  type: text", 1)
	pkg := newTestPackage(t, textYAML)
	writeFile(t, filepath.Join(pkg, "fixtures/withings-measures.json"), "hello plain text\nline two")
	writeFile(t, filepath.Join(pkg, "index.html"), `<!doctype html><html><head><link rel="stylesheet" href="style.css"></head><body><pre id="out" style="margin:0;font-size:8px;line-height:1;overflow:hidden">{{ .Data }}</pre></body></html>`)

	if err := pipeline.Validate(context.Background(), pkg); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	got, err := pipeline.Transform(context.Background(), pipeline.Options{PackageDir: pkg})
	if err != nil {
		t.Fatalf("Transform failed: %v", err)
	}
	text, ok := got.(string)
	if !ok || text != "hello plain text\nline two" {
		t.Fatalf("Transform = %#v (%T), want raw text string", got, got)
	}

	genAt := time.Unix(1796083200, 0).UTC()
	doc, err := pipeline.Compose(context.Background(), pipeline.Options{
		PackageDir:  pkg,
		GeneratedAt: &genAt,
		EnvLookup:   mapEnv(map[string]string{"TZ": "UTC"}),
	})
	if err != nil {
		t.Fatalf("Compose failed: %v", err)
	}
	if !strings.Contains(string(doc.HTML), "hello plain text\nline two") {
		t.Fatalf("composed HTML missing text payload: %s", doc.HTML)
	}

	artifact, err := pipeline.Render(context.Background(), pipeline.Options{
		PackageDir:  pkg,
		GeneratedAt: &genAt,
		EnvLookup:   mapEnv(map[string]string{"TZ": "UTC"}),
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(artifact.Bytes))
	if err != nil {
		t.Fatalf("decode PNG: %v", err)
	}
	if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 48 {
		t.Fatalf("PNG size = %dx%d, want 64x48", img.Bounds().Dx(), img.Bounds().Dy())
	}

	// Invalid UTF-8 fails in transform stage.
	badUTF8Pkg := newTestPackage(t, textYAML)
	writeFile(t, filepath.Join(badUTF8Pkg, "fixtures/withings-measures.json"), "\xff\xfe")
	_, err = pipeline.Transform(context.Background(), pipeline.Options{PackageDir: badUTF8Pkg})
	assertStage(t, err, pipeline.StageTransform)

	// Canceled context fails in transform stage.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = pipeline.Transform(canceledCtx, pipeline.Options{PackageDir: pkg})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Transform err = %v, want context.Canceled", err)
	}
}

func TestCompose(t *testing.T) {
	dir := newTestPackage(t, minimalYAML)
	genAt := time.Unix(1796083200, 0).UTC()
	doc, err := pipeline.Compose(context.Background(), pipeline.Options{
		PackageDir:  dir,
		GeneratedAt: &genAt,
		EnvLookup:   mapEnv(map[string]string{"TZ": "UTC"}),
	})
	if err != nil {
		t.Fatalf("Compose failed: %v", err)
	}
	if doc.Location != nil {
		t.Fatalf("doc.Location = %v, want nil (avoid time.Local race)", doc.Location)
	}
	html := string(doc.HTML)
	if !strings.Contains(html, `"generatedAt":1796083200`) || !strings.Contains(html, `"timezone":"UTC"`) {
		t.Fatalf("composed HTML missing render context: %s", html)
	}
	if !strings.Contains(html, `"title":"WEIGHT"`) {
		t.Fatalf("composed HTML missing transformed title: %s", html)
	}

	// Missing template key fails in compose stage.
	writeFile(t, filepath.Join(dir, "index.html"), `{{ .Data.no_such_field }}`)
	_, err = pipeline.Compose(context.Background(), pipeline.Options{PackageDir: dir})
	assertStage(t, err, pipeline.StageCompose)
}

func TestRenderAndDebugDir(t *testing.T) {
	yamlWithUnsetDest := minimalYAML + `destination:
  type: http
  url: ${UNSET_DEST_URL}
`
	dir := newTestPackage(t, yamlWithUnsetDest)
	debugDir := filepath.Join(t.TempDir(), "dbg")
	// Pre-create a debug file with looser permissions to verify replacement tightens it to 0600.
	if err := os.MkdirAll(debugDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(debugDir, "01-raw.json"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	genAt := time.Unix(1796083200, 0).UTC()

	artifact, err := pipeline.Render(context.Background(), pipeline.Options{
		PackageDir:  dir,
		GeneratedAt: &genAt,
		DebugDir:    debugDir,
		EnvLookup:   mapEnv(map[string]string{}),
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(artifact.Bytes))
	if err != nil {
		t.Fatalf("decode PNG: %v", err)
	}
	if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 48 {
		t.Fatalf("PNG size = %dx%d, want 64x48", img.Bounds().Dx(), img.Bounds().Dy())
	}

	for _, name := range []string{
		"01-raw.json",
		"02-transformed.json",
		"03-composed.html",
		"04-rendered.png",
		"05-encoded.png",
	} {
		info, err := os.Stat(filepath.Join(debugDir, name))
		if err != nil {
			t.Fatalf("missing debug file %s: %v", name, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("debug file %s perm = %o, want 0600", name, perm)
		}
	}

	// Layout overflow writes 04-rendered.png then fails in encode stage.
	overflowDir := newTestPackage(t, minimalYAML)
	writeFile(t, filepath.Join(overflowDir, "style.css"), "html, body { margin: 0; padding: 0; width: 64px; height: 200px; background: #fff; }\n")
	overflowDebug := filepath.Join(t.TempDir(), "overflow-dbg")
	_, err = pipeline.Render(context.Background(), pipeline.Options{
		PackageDir:  overflowDir,
		GeneratedAt: &genAt,
		DebugDir:    overflowDebug,
	})
	assertStage(t, err, pipeline.StageEncode)
	if _, err := os.Stat(filepath.Join(overflowDebug, "04-rendered.png")); err != nil {
		t.Fatalf("expected 04-rendered.png on overflow: %v", err)
	}
	if _, err := os.Stat(filepath.Join(overflowDebug, "05-encoded.png")); !os.IsNotExist(err) {
		t.Fatalf("05-encoded.png should not exist on overflow: %v", err)
	}

	// JS runtime error fails in render stage.
	jsErrDir := newTestPackage(t, minimalYAML)
	writeFile(t, filepath.Join(jsErrDir, "chart.js"), "throw new Error('boom');\n")
	_, err = pipeline.Render(context.Background(), pipeline.Options{PackageDir: jsErrDir})
	assertStage(t, err, pipeline.StageRender)

	// Missing asset fails in render stage.
	missDir := newTestPackage(t, minimalYAML)
	_ = os.Remove(filepath.Join(missDir, "style.css"))
	_, err = pipeline.Render(context.Background(), pipeline.Options{PackageDir: missDir})
	assertStage(t, err, pipeline.StageRender)
}

func TestRunDelivery(t *testing.T) {
	genAt := time.Unix(1796083200, 0).UTC()

	// File destination (relative to package dir).
	filePkg := newTestPackage(t, minimalYAML+`destination:
  type: file
  path: out/weight.png
`)
	if err := os.MkdirAll(filepath.Join(filePkg, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  filePkg,
		GeneratedAt: &genAt,
	}, false, ""); err != nil {
		t.Fatalf("Run file destination failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filePkg, "out/weight.png")); err != nil {
		t.Fatalf("output file missing: %v", err)
	}

	// Stdout destination.
	stdoutPkg := newTestPackage(t, minimalYAML+`destination:
  type: stdout
`)
	var out bytes.Buffer
	if err := pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  stdoutPkg,
		GeneratedAt: &genAt,
		Stdout:      &out,
	}, false, ""); err != nil {
		t.Fatalf("Run stdout destination failed: %v", err)
	}
	if _, err := png.Decode(bytes.NewReader(out.Bytes())); err != nil {
		t.Fatalf("stdout output is not a valid PNG: %v", err)
	}

	// HTTP destination (local httptest server).
	var gotMethod, gotCT string
	var gotBody []byte
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotMethod = r.Method
		gotCT = r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	secretToken := "super-secret-token-xyz"
	secretURL := srv.URL + "/plugin_settings/" + secretToken + "/image"
	httpPkg := newTestPackage(t, minimalYAML+`destination:
  type: http
  url: ${WEBHOOK_URL}
  timeout: 5s
`)
	if err := pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  httpPkg,
		GeneratedAt: &genAt,
		EnvLookup:   mapEnv(map[string]string{"WEBHOOK_URL": secretURL}),
	}, false, ""); err != nil {
		t.Fatalf("Run http destination failed: %v", err)
	}
	if hits.Load() != 1 || gotMethod != http.MethodPost || gotCT != "image/png" {
		t.Fatalf("http request: hits=%d method=%q ct=%q", hits.Load(), gotMethod, gotCT)
	}
	if _, err := png.Decode(bytes.NewReader(gotBody)); err != nil {
		t.Fatalf("uploaded body is not a valid PNG: %v", err)
	}

	// Dry run never hits the server even with unset destination URL, and writes outPath.
	hits.Store(0)
	dryOut := filepath.Join(t.TempDir(), "dry.png")
	if err := pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  httpPkg,
		GeneratedAt: &genAt,
		EnvLookup:   mapEnv(map[string]string{}),
	}, true, dryOut); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("dry-run hit server %d times", hits.Load())
	}
	if _, err := os.Stat(dryOut); err != nil {
		t.Fatalf("dry-run output missing: %v", err)
	}

	// Non-dry run rejects outPath.
	assertStage(t, pipeline.Run(context.Background(), pipeline.Options{
		PackageDir: httpPkg,
		EnvLookup:  mapEnv(map[string]string{"WEBHOOK_URL": secretURL}),
	}, false, dryOut), pipeline.StageDeliver)

	// Non-dry run rejects missing destination.
	noDestPkg := newTestPackage(t, minimalYAML)
	assertStage(t, pipeline.Run(context.Background(), pipeline.Options{
		PackageDir: noDestPkg,
	}, false, ""), pipeline.StageDeliver)

	// Unset destination URL fails before Acquire.
	brokenSrcPkg := newTestPackage(t, strings.Replace(minimalYAML, "fixtures/withings-measures.json", "does-not-exist.json", 1)+`destination:
  type: http
  url: ${WEBHOOK_URL}
`)
	assertStage(t, pipeline.Run(context.Background(), pipeline.Options{
		PackageDir: brokenSrcPkg,
		EnvLookup:  mapEnv(map[string]string{}),
	}, false, ""), pipeline.StageDeliver)

	// Invalid expanded URL fails without leaking secret.
	badURLErr := pipeline.Run(context.Background(), pipeline.Options{
		PackageDir: httpPkg,
		EnvLookup:  mapEnv(map[string]string{"WEBHOOK_URL": "ftp://example.com/" + secretToken}),
	}, false, "")
	assertStage(t, badURLErr, pipeline.StageDeliver)
	if strings.Contains(badURLErr.Error(), secretToken) {
		t.Fatalf("error leaked secret token: %v", badURLErr)
	}

	// Non-2xx response fails without leaking secret URL or token.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "echo "+secretToken)
	}))
	defer failSrv.Close()
	failURL := failSrv.URL + "/plugin_settings/" + secretToken + "/image"
	httpErr := pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  httpPkg,
		GeneratedAt: &genAt,
		EnvLookup:   mapEnv(map[string]string{"WEBHOOK_URL": failURL}),
	}, false, "")
	assertStage(t, httpErr, pipeline.StageDeliver)
	if strings.Contains(httpErr.Error(), secretToken) || strings.Contains(httpErr.Error(), failURL) {
		t.Fatalf("http error leaked secret: %v", httpErr)
	}

	// Stage failure prevents delivery.
	hits.Store(0)
	writeFile(t, filepath.Join(httpPkg, "chart.js"), "throw new Error('render fail');\n")
	err := pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  httpPkg,
		GeneratedAt: &genAt,
		EnvLookup:   mapEnv(map[string]string{"WEBHOOK_URL": secretURL}),
	}, false, "")
	assertStage(t, err, pipeline.StageRender)
	if hits.Load() != 0 {
		t.Fatalf("failed run delivered %d times", hits.Load())
	}

	// Canceled context prevents delivery.
	cancelPkg := newTestPackage(t, minimalYAML+`destination:
  type: http
  url: ${WEBHOOK_URL}
`)
	hits.Store(0)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	err = pipeline.Run(canceledCtx, pipeline.Options{
		PackageDir:  cancelPkg,
		GeneratedAt: &genAt,
		EnvLookup:   mapEnv(map[string]string{"WEBHOOK_URL": secretURL}),
	}, false, "")
	if err == nil {
		t.Fatal("canceled Run unexpectedly succeeded")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Run err = %v, want context.Canceled", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("canceled run delivered %d times", hits.Load())
	}
}

func TestRunFileDestinationContainment(t *testing.T) {
	genAt := time.Unix(1796083200, 0).UTC()

	// Absolute destination path outside the package is allowed.
	absOut := filepath.Join(t.TempDir(), "abs.png")
	absPkg := newTestPackage(t, minimalYAML+"destination:\n  type: file\n  path: "+absOut+"\n")
	if err := pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  absPkg,
		GeneratedAt: &genAt,
	}, false, ""); err != nil {
		t.Fatalf("Run absolute destination failed: %v", err)
	}
	if _, err := os.Stat(absOut); err != nil {
		t.Fatalf("absolute output file missing: %v", err)
	}

	// Lexical traversal, backslash, and "." are rejected before Acquire.
	for _, badPath := range []string{
		"../../outside.png",
		"out/../../../outside.png",
		`out\..\outside.png`,
		".",
	} {
		t.Run("reject_"+badPath, func(t *testing.T) {
			pkg := newTestPackage(t, strings.Replace(minimalYAML, "fixtures/withings-measures.json", "does-not-exist.json", 1)+
				"destination:\n  type: file\n  path: ${DEST_PATH}\n")
			err := pipeline.Run(context.Background(), pipeline.Options{
				PackageDir: pkg,
				EnvLookup:  mapEnv(map[string]string{"DEST_PATH": badPath}),
			}, false, "")
			assertStage(t, err, pipeline.StageDeliver)
		})
	}

	// Symlink directory escaping the package is rejected.
	outsideDir := t.TempDir()
	dirLinkPkg := newTestPackage(t, minimalYAML+"destination:\n  type: file\n  path: out/sub/weight.png\n")
	if err := os.Symlink(outsideDir, filepath.Join(dirLinkPkg, "out")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	assertStage(t, pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  dirLinkPkg,
		GeneratedAt: &genAt,
	}, false, ""), pipeline.StageDeliver)

	// Symlink target file escaping the package is rejected.
	outsideFile := filepath.Join(outsideDir, "target.png")
	writeFile(t, outsideFile, "old")
	fileLinkPkg := newTestPackage(t, minimalYAML+"destination:\n  type: file\n  path: out/weight.png\n")
	if err := os.MkdirAll(filepath.Join(fileLinkPkg, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(fileLinkPkg, "out/weight.png")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	assertStage(t, pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  fileLinkPkg,
		GeneratedAt: &genAt,
	}, false, ""), pipeline.StageDeliver)

	// Dangling symlink pointing outside the package is rejected.
	danglingPkg := newTestPackage(t, minimalYAML+"destination:\n  type: file\n  path: out/weight.png\n")
	if err := os.MkdirAll(filepath.Join(danglingPkg, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "missing.png"), filepath.Join(danglingPkg, "out/weight.png")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	assertStage(t, pipeline.Run(context.Background(), pipeline.Options{
		PackageDir:  danglingPkg,
		GeneratedAt: &genAt,
	}, false, ""), pipeline.StageDeliver)
}

func TestRenderRejectsUnsafeDebugDir(t *testing.T) {
	dir := newTestPackage(t, minimalYAML)
	genAt := time.Unix(1796083200, 0).UTC()

	t.Run("rejects symlink", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "debug-link")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink not supported: %v", err)
		}
		_, err := pipeline.Render(context.Background(), pipeline.Options{
			PackageDir:  dir,
			GeneratedAt: &genAt,
			DebugDir:    link,
		})
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink debug dir error, got %v", err)
		}
	})

	t.Run("rejects overly permissive dir", func(t *testing.T) {
		wide := filepath.Join(t.TempDir(), "wide-debug")
		if err := os.Mkdir(wide, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(wide, 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := pipeline.Render(context.Background(), pipeline.Options{
			PackageDir:  dir,
			GeneratedAt: &genAt,
			DebugDir:    wide,
		})
		if err == nil || !strings.Contains(err.Error(), "permissive") {
			t.Fatalf("expected permissive debug dir error, got %v", err)
		}
	})
}
