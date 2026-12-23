package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testPackageHTML = `<!doctype html>
<html>
<head><meta charset="utf-8"><style>
html, body { margin: 0; padding: 0; width: 120px; height: 60px; background: #ffffff; color: #000000; }
#box { width: 40px; height: 20px; background: #000000; }
</style></head>
<body>
<div id="box"></div>
<script>
window.data = {{ .Data }};
window.renderContext = {{ .Context }};
</script>
</body>
</html>
`

func writeStagePackage(t *testing.T, yamlContent, dataJSON, html string) string {
	t.Helper()
	dir := t.TempDir()
	writePackageFile(t, dir, "pipeline.yaml", yamlContent)
	if dataJSON != "" {
		writePackageFile(t, dir, "data.json", dataJSON)
	}
	if html == "" {
		html = testPackageHTML
	}
	writePackageFile(t, dir, "index.html", html)
	return dir
}

func makeRenderYAML(sourceYAML, destYAML string) string {
	if sourceYAML == "" {
		sourceYAML = "  type: file\n  path: data.json\n"
	}
	s := "version: 1\nname: stage-test\nsource:\n" + sourceYAML +
		"transform:\n  type: identity\n" +
		"render:\n  type: html\n  backend: webengine\n  template: index.html\n  width: 120\n  height: 60\n" +
		"encode:\n  format: png\n  palette: [\"#ffffff\", \"#aaaaaa\", \"#555555\", \"#000000\"]\n"
	if destYAML != "" {
		s += "destination:\n" + destYAML
	}
	return s
}

func runCLIWithInput(t *testing.T, stdin string, args ...string) (int, []byte, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := execute(context.Background(), args, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.Bytes(), stderr.String()
}

func assertValidPNG(t *testing.T, data []byte, wantW, wantH int) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode PNG: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != wantW || b.Dy() != wantH {
		t.Fatalf("PNG size = %dx%d, want %dx%d", b.Dx(), b.Dy(), wantW, wantH)
	}
	pal, ok := img.(*image.Paletted)
	if !ok {
		t.Fatalf("PNG decoded as %T, want *image.Paletted", img)
	}
	if len(pal.Palette) != 4 {
		t.Fatalf("palette len = %d, want 4", len(pal.Palette))
	}
}

func TestFetchSources(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		raw := `{"hello":"world","n":1}`
		dir := writeStagePackage(t, makeRenderYAML("", ""), raw, "")
		code, stdout, stderr := runCLIWithInput(t, "", "fetch", dir)
		if code != exitOK {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if string(stdout) != raw {
			t.Fatalf("stdout=%q want=%q", string(stdout), raw)
		}
	})

	t.Run("stdin", func(t *testing.T) {
		raw := `{"from":"stdin"}`
		dir := writeStagePackage(t, makeRenderYAML("  type: stdin\n", ""), "", "")
		code, stdout, stderr := runCLIWithInput(t, raw, "fetch", dir)
		if code != exitOK {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if string(stdout) != raw {
			t.Fatalf("stdout=%q want=%q", string(stdout), raw)
		}
	})

	t.Run("exec", func(t *testing.T) {
		dir := writeStagePackage(t, makeRenderYAML("  type: exec\n  command: printf\n  args: ['{\"from\":\"exec\"}']\n", ""), "", "")
		code, stdout, stderr := runCLIWithInput(t, "", "fetch", dir)
		if code != exitOK {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if string(stdout) != `{"from":"exec"}` {
			t.Fatalf("stdout=%q want exec JSON", string(stdout))
		}
	})
}

func TestTransform(t *testing.T) {
	t.Run("jq emits newline terminated json without html escaping", func(t *testing.T) {
		yaml := strings.Replace(makeRenderYAML("", ""), "  type: identity", "  type: jq\n  expr: '{label: (.tag + \" & ok\")}'", 1)
		dir := writeStagePackage(t, yaml, `{"tag":"<b>hi</b>"}`, "")
		code, stdout, stderr := runCLIWithInput(t, "", "transform", dir)
		if code != exitOK {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if !bytes.HasSuffix(stdout, []byte("\n")) {
			t.Fatalf("stdout=%q missing trailing newline", string(stdout))
		}
		if bytes.Contains(stdout, []byte(`\u003c`)) {
			t.Fatalf("stdout=%q unexpectedly HTML-escaped", string(stdout))
		}
		var got map[string]string
		if err := json.Unmarshal(stdout, &got); err != nil {
			t.Fatalf("unmarshal stdout %q: %v", string(stdout), err)
		}
		if got["label"] != "<b>hi</b> & ok" {
			t.Fatalf("got label=%q want=%q", got["label"], "<b>hi</b> & ok")
		}
	})

	t.Run("malformed json fails", func(t *testing.T) {
		dir := writeStagePackage(t, makeRenderYAML("", ""), `{bad`, "")
		code, stdout, stderr := runCLIWithInput(t, "", "transform", dir)
		if code != exitError || len(stdout) != 0 || !strings.Contains(stderr, "transform:") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
	})

	t.Run("multi-value json fails", func(t *testing.T) {
		dir := writeStagePackage(t, makeRenderYAML("", ""), `{"a":1}{"b":2}`, "")
		code, stdout, stderr := runCLIWithInput(t, "", "transform", dir)
		if code != exitError || len(stdout) != 0 || !strings.Contains(stderr, "transform:") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
	})

	t.Run("jq producing zero or multiple values fails", func(t *testing.T) {
		for name, expr := range map[string]string{
			"zero":     "empty",
			"multiple": "1, 2",
		} {
			t.Run(name, func(t *testing.T) {
				yaml := strings.Replace(makeRenderYAML("", ""), "  type: identity", "  type: jq\n  expr: \""+expr+"\"", 1)
				dir := writeStagePackage(t, yaml, `{}`, "")
				code, stdout, stderr := runCLIWithInput(t, "", "transform", dir)
				if code != exitError || len(stdout) != 0 || !strings.Contains(stderr, "transform:") {
					t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
				}
			})
		}
	})
}

func TestCompose(t *testing.T) {
	dir := writeStagePackage(t, makeRenderYAML("", ""), `{"title":"demo"}`, "")

	t.Run("stdout default and dash", func(t *testing.T) {
		for _, args := range [][]string{
			{"compose", dir, "--generated-at", "2026-12-23T03:00:00Z"},
			{"compose", dir, "-o", "-", "--generated-at", "2026-12-23T03:00:00Z"},
		} {
			code, stdout, stderr := runCLIWithInput(t, "", args...)
			if code != exitOK {
				t.Fatalf("args=%v exit=%d stderr=%q", args, code, stderr)
			}
			body := string(stdout)
			if !strings.Contains(body, `"title":"demo"`) || !strings.Contains(body, `"generatedAt":1797994800`) {
				t.Fatalf("unexpected composed HTML: %s", body)
			}
		}
	})

	t.Run("writes file atomically", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "composed.html")
		code, stdout, stderr := runCLIWithInput(t, "", "compose", dir, "-o", out, "--generated-at", "2026-12-23T03:00:00Z")
		if code != exitOK || len(stdout) != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read output: %v", err)
		}
		if !strings.Contains(string(data), `"title":"demo"`) {
			t.Fatalf("unexpected file HTML: %s", string(data))
		}
	})

	t.Run("invalid generated-at creates no file", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "bad.html")
		code, stdout, stderr := runCLIWithInput(t, "", "compose", dir, "-o", out, "--generated-at", "not-a-time")
		if code != exitError || len(stdout) != 0 || !strings.Contains(stderr, "--generated-at") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("expected no output file, stat err=%v", err)
		}
	})
}

func TestRenderAndDebugDir(t *testing.T) {
	destYAML := "  type: http\n  url: ${UNSET_SECRET_URL}\n"
	dir := writeStagePackage(t, makeRenderYAML("", destYAML), `{"ok":true}`, "")

	t.Run("requires -o", func(t *testing.T) {
		code, stdout, stderr := runCLIWithInput(t, "", "render", dir)
		if code != exitError || len(stdout) != 0 || !strings.Contains(stderr, "-o/--out") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
	})

	t.Run("writes PNG file and debug dir without expanding destination", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "out.png")
		debugDir := filepath.Join(t.TempDir(), "debug")
		code, stdout, stderr := runCLIWithInput(t, "", "render", dir, "-o", out, "--debug-dir", debugDir)
		if code != exitOK || len(stdout) != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read PNG: %v", err)
		}
		assertValidPNG(t, data, 120, 60)

		for _, name := range []string{
			"01-raw.json",
			"02-transformed.json",
			"03-composed.html",
			"04-rendered.png",
			"05-encoded.png",
		} {
			info, err := os.Stat(filepath.Join(debugDir, name))
			if err != nil {
				t.Fatalf("missing debug artifact %s: %v", name, err)
			}
			if mode := info.Mode().Perm(); mode != 0o600 {
				t.Fatalf("debug artifact %s mode=%o want 0600", name, mode)
			}
		}
	})

	t.Run("writes PNG to stdout with -o -", func(t *testing.T) {
		code, stdout, stderr := runCLIWithInput(t, "", "render", dir, "-o", "-")
		if code != exitOK {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		assertValidPNG(t, stdout, 120, 60)
	})
}

func TestPreview(t *testing.T) {
	// Broken configured source and unset secret destination must both be ignored.
	yaml := makeRenderYAML("  type: file\n  path: ${UNSET_SOURCE}\n", "  type: http\n  url: ${UNSET_SECRET_URL}\n")
	dir := writeStagePackage(t, yaml, "", "")
	writePackageFile(t, dir, "fixtures/sample.json", `{"preview":true}`)

	extFixture := filepath.Join(t.TempDir(), "ext.json")
	if err := os.WriteFile(extFixture, []byte(`{"external":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("relative fixture inside package", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "preview.png")
		code, stdout, stderr := runCLIWithInput(t, "", "preview", dir, "--fixture", "fixtures/sample.json", "-o", out)
		if code != exitOK || len(stdout) != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		assertValidPNG(t, data, 120, 60)
	})

	t.Run("external absolute fixture", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "preview-ext.png")
		code, stdout, stderr := runCLIWithInput(t, "", "preview", dir, "--fixture", extFixture, "-o", out)
		if code != exitOK || len(stdout) != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		assertValidPNG(t, data, 120, 60)
	})

	t.Run("requires fixture and -o", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "none.png")
		if code, _, stderr := runCLIWithInput(t, "", "preview", dir, "-o", out); code != exitError || !strings.Contains(stderr, "--fixture") {
			t.Fatalf("missing --fixture: exit=%d stderr=%q", code, stderr)
		}
		if code, _, stderr := runCLIWithInput(t, "", "preview", dir, "--fixture", "fixtures/sample.json"); code != exitError || !strings.Contains(stderr, "-o/--out") {
			t.Fatalf("missing -o: exit=%d stderr=%q", code, stderr)
		}
	})
}

func TestRunAndDryRun(t *testing.T) {
	t.Run("file destination", func(t *testing.T) {
		dir := writeStagePackage(t, makeRenderYAML("", "  type: file\n  path: out/result.png\n"), `{"ok":true}`, "")
		if err := os.MkdirAll(filepath.Join(dir, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runCLIWithInput(t, "", "run", dir)
		if code != exitOK || len(stdout) != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		data, err := os.ReadFile(filepath.Join(dir, "out/result.png"))
		if err != nil {
			t.Fatal(err)
		}
		assertValidPNG(t, data, 120, 60)
	})

	t.Run("stdout destination", func(t *testing.T) {
		dir := writeStagePackage(t, makeRenderYAML("", "  type: stdout\n"), `{"ok":true}`, "")
		code, stdout, stderr := runCLIWithInput(t, "", "run", dir)
		if code != exitOK {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		assertValidPNG(t, stdout, 120, 60)
	})

	t.Run("local httptest destination success", func(t *testing.T) {
		var gotMethod, gotCT string
		var gotBody []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotCT = r.Header.Get("Content-Type")
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		t.Setenv("IMPRINT_TEST_WEBHOOK", srv.URL+"/secret-token-12345")
		dir := writeStagePackage(t, makeRenderYAML("", "  type: http\n  url: ${IMPRINT_TEST_WEBHOOK}\n"), `{"ok":true}`, "")
		code, stdout, stderr := runCLIWithInput(t, "", "run", dir)
		if code != exitOK || len(stdout) != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		if gotMethod != http.MethodPost || gotCT != "image/png" {
			t.Fatalf("method=%q content-type=%q", gotMethod, gotCT)
		}
		assertValidPNG(t, gotBody, 120, 60)
	})

	t.Run("local httptest destination failure hides url and secret", func(t *testing.T) {
		const secretToken = "super-secret-webhook-token-xyz"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
		}))
		defer srv.Close()

		secretURL := srv.URL + "/" + secretToken
		t.Setenv("IMPRINT_TEST_WEBHOOK", secretURL)
		dir := writeStagePackage(t, makeRenderYAML("", "  type: http\n  url: ${IMPRINT_TEST_WEBHOOK}\n"), `{"ok":true}`, "")
		code, stdout, stderr := runCLIWithInput(t, "", "run", dir)
		if code != exitError || len(stdout) != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		if strings.Contains(stderr, secretURL) || strings.Contains(stderr, secretToken) || strings.Contains(stderr, srv.URL) {
			t.Fatalf("stderr leaked destination URL/secret: %q", stderr)
		}
	})

	t.Run("dry-run skips destination and supports -o file, -o -, and --fixture", func(t *testing.T) {
		called := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		dir := writeStagePackage(t, makeRenderYAML("  type: file\n  path: ${UNSET_SRC}\n", "  type: http\n  url: ${UNSET_DEST}\n"), "", "")
		writePackageFile(t, dir, "fixtures/f.json", `{"ok":true}`)

		out := filepath.Join(t.TempDir(), "dry.png")
		code, stdout, stderr := runCLIWithInput(t, "", "run", dir, "--dry-run", "--fixture", "fixtures/f.json", "-o", out)
		if code != exitOK || len(stdout) != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		if called {
			t.Fatal("dry-run must not call destination")
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		assertValidPNG(t, data, 120, 60)

		code, stdout, stderr = runCLIWithInput(t, "", "run", dir, "--dry-run", "--fixture", "fixtures/f.json", "-o", "-")
		if code != exitOK {
			t.Fatalf("dry-run -o -: exit=%d stderr=%q", code, stderr)
		}
		assertValidPNG(t, stdout, 120, 60)

		code, stdout, stderr = runCLIWithInput(t, "", "run", dir, "--dry-run", "--fixture", "fixtures/f.json")
		if code != exitOK || len(stdout) != 0 {
			t.Fatalf("dry-run no -o: exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
	})

	t.Run("rejects --fixture and -o without --dry-run and missing destination", func(t *testing.T) {
		dir := writeStagePackage(t, makeRenderYAML("", ""), `{"ok":true}`, "")
		writePackageFile(t, dir, "fixtures/f.json", `{"ok":true}`)

		if code, _, stderr := runCLIWithInput(t, "", "run", dir, "--fixture", "fixtures/f.json"); code != exitError || !strings.Contains(stderr, "--fixture") {
			t.Fatalf("--fixture without --dry-run: exit=%d stderr=%q", code, stderr)
		}
		if code, _, stderr := runCLIWithInput(t, "", "run", dir, "-o", filepath.Join(t.TempDir(), "x.png")); code != exitError || !strings.Contains(stderr, "--dry-run") {
			t.Fatalf("-o without --dry-run: exit=%d stderr=%q", code, stderr)
		}
		if code, _, stderr := runCLIWithInput(t, "", "run", dir); code != exitError || !strings.Contains(stderr, "deliver:") {
			t.Fatalf("missing destination: exit=%d stderr=%q", code, stderr)
		}
	})

	t.Run("unset destination env fails before running exec source", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "ran")
		yaml := makeRenderYAML(
			"  type: exec\n  command: touch\n  args: [\""+marker+"\"]\n",
			"  type: http\n  url: ${UNSET_SECRET_URL}\n",
		)
		writePackageFile(t, dir, "pipeline.yaml", yaml)
		writePackageFile(t, dir, "index.html", testPackageHTML)

		code, stdout, stderr := runCLIWithInput(t, "", "run", dir)
		if code != exitError || len(stdout) != 0 || !strings.Contains(stderr, "deliver:") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, string(stdout), stderr)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("exec source ran despite invalid destination: stat err=%v", err)
		}
	})
}

func TestRenderFailuresLeaveNoOutputFile(t *testing.T) {
	tests := []struct {
		name string
		html string
		want string
	}{
		{
			name: "missing template key",
			html: `<!doctype html><body>{{ .Missing }}</body>`,
			want: "compose:",
		},
		{
			name: "js runtime error",
			html: `<!doctype html><body><script>throw new Error("boom")</script></body>`,
			want: "render:",
		},
		{
			name: "missing asset",
			html: `<!doctype html><head><link rel="stylesheet" href="missing.css"></head><body>ok</body>`,
			want: "render:",
		},
		{
			name: "layout overflow",
			html: `<!doctype html><head><style>html,body{margin:0;width:120px;height:200px;}</style></head><body>tall</body>`,
			want: "encode:",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeStagePackage(t, makeRenderYAML("", ""), `{"ok":true}`, tc.html)
			out := filepath.Join(t.TempDir(), "out.png")
			code, stdout, stderr := runCLIWithInput(t, "", "render", dir, "-o", out)
			if code != exitError {
				t.Fatalf("exit=%d want=%d stderr=%q", code, exitError, stderr)
			}
			if len(stdout) != 0 {
				t.Fatalf("stdout=%q want empty", string(stdout))
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("stderr=%q want substring %q", stderr, tc.want)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("output file should not exist on failure, stat err=%v", err)
			}
		})
	}
}

func TestUnsupportedCommandsAbsent(t *testing.T) {
	for _, name := range []string{"publish", "auth"} {
		code, stdout, stderr := runCLIWithInput(t, "", name)
		if code != exitError || len(stdout) != 0 || !strings.Contains(stderr, "unknown command") {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q", name, code, string(stdout), stderr)
		}
	}
}

func TestSubprocessTimezoneSensitivity(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "imprint")
	build := exec.Command("go", "build", "-tags", "webengine_nonet", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build imprint: %v\n%s", err, out)
	}

	dir := writeStagePackage(t, makeRenderYAML("", ""), `{"ok":true}`, "")
	runWithTZ := func(tz string) string {
		t.Helper()
		cmd := exec.Command(bin, "compose", dir, "--generated-at", "2026-12-23T03:00:00Z")
		cmd.Env = append(os.Environ(), "TZ="+tz)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("compose TZ=%s: %v", tz, err)
		}
		return string(out)
	}

	sydney := runWithTZ("Australia/Sydney")
	utc := runWithTZ("UTC")
	if !strings.Contains(sydney, `"timezone":"Australia/Sydney"`) {
		t.Fatalf("sydney compose missing timezone: %s", sydney)
	}
	if !strings.Contains(utc, `"timezone":"UTC"`) {
		t.Fatalf("utc compose missing timezone: %s", utc)
	}
	if sydney == utc {
		t.Fatal("expected TZ=Australia/Sydney and TZ=UTC outputs to differ")
	}
}
