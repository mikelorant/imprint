package config

import (
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const minimalYAML = `version: 1
name: weight
source:
  type: stdin
render:
  type: html
  backend: webengine
  template: index.html
  width: 800
  height: 480
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
`

const fullYAML = `version: 1
name: weight
source:
  type: exec
  command: ${WITHINGS}
  args: [measurements, "${FORMAT}"]
  timeout: 1s
  max_bytes: 1024
transform:
  type: jq
  file: transform.jq
  timeout: 2s
render:
  type: html
  backend: webengine
  template: index.html
  width: 800
  height: 480
  javascript: false
  timeout: 3s
encode:
  format: png
  bit_depth: 2
  palette: ["#FFFFFF", "#aaaaaa", "#555555", "#000000"]
  dithering: none
  overflow: error
destination:
  type: file
  path: ${OUT}/weight.png
`

func writePackage(t *testing.T, yaml string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// replaced returns yaml with old, which must be present, replaced once.
func replaced(t *testing.T, yaml, old, new string) string {
	t.Helper()
	if !strings.Contains(yaml, old) {
		t.Fatalf("%q is not in the YAML", old)
	}
	return strings.Replace(yaml, old, new, 1)
}

func TestLoadMinimalAppliesDefaults(t *testing.T) {
	got, err := Load(writePackage(t, minimalYAML))
	if err != nil {
		t.Fatal(err)
	}
	depth := 2
	want := Config{
		Version:   1,
		Name:      "weight",
		Source:    SourceConfig{Type: "stdin", Timeout: &Duration{15 * time.Second}},
		Transform: TransformConfig{Type: "identity", Timeout: &Duration{5 * time.Second}},
		Render: RenderConfig{
			Type: "html", Backend: "webengine", Template: "index.html",
			Width: 800, Height: 480, Timeout: &Duration{15 * time.Second},
		},
		Encode: EncodeConfig{
			Format: "png", BitDepth: &depth,
			Palette:   []string{"#ffffff", "#aaaaaa", "#555555", "#000000"},
			Dithering: "none", Overflow: "error",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, want %+v", got, want)
	}
	if !got.Render.JavaScriptEnabled() {
		t.Error("JavaScriptEnabled = false, want true by default")
	}
}

func TestLoadFullKeepsValuesAndVariables(t *testing.T) {
	got, err := Load(writePackage(t, fullYAML))
	if err != nil {
		t.Fatal(err)
	}
	depth, maxBytes, javascript := 2, int64(1024), false
	want := Config{
		Version: 1,
		Name:    "weight",
		Source: SourceConfig{
			Type: "exec", Command: "${WITHINGS}", Args: []string{"measurements", "${FORMAT}"},
			Timeout: &Duration{time.Second}, MaxBytes: &maxBytes,
		},
		Transform: TransformConfig{Type: "jq", File: "transform.jq", Timeout: &Duration{2 * time.Second}},
		Render: RenderConfig{
			Type: "html", Backend: "webengine", Template: "index.html",
			Width: 800, Height: 480, JavaScript: &javascript, Timeout: &Duration{3 * time.Second},
		},
		Encode: EncodeConfig{
			Format: "png", BitDepth: &depth,
			Palette:   []string{"#FFFFFF", "#aaaaaa", "#555555", "#000000"},
			Dithering: "none", Overflow: "error",
		},
		Destination: &DestinationConfig{Type: "file", Path: "${OUT}/weight.png"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, want %+v", got, want)
	}
	if got.Render.JavaScriptEnabled() {
		t.Error("JavaScriptEnabled = true, want false")
	}
}

func TestLoadRejectsBadYAML(t *testing.T) {
	tests := []struct {
		name, yaml, want string
	}{
		{"empty", "", "file is empty"},
		{"syntax", "version: [", "yaml:"},
		{"unknown field", minimalYAML + "timezone: UTC\n", "field timezone not found"},
		{"unknown nested field", replaced(t, minimalYAML, "  type: stdin", "  type: stdin\n  bogus: x"), "field bogus not found"},
		{"duplicate key", minimalYAML + "name: again\n", "already defined"},
		{"trailing document", minimalYAML + "---\nversion: 1\n", "more than one YAML document"},
		{"trailing empty document", minimalYAML + "---\n", "more than one YAML document"},
		{"trailing malformed document", minimalYAML + "---\n[\n", "yaml:"},
		{"duration without unit", replaced(t, minimalYAML, "  type: stdin", "  type: stdin\n  timeout: 15"), "missing unit"},
		{"duration not a duration", replaced(t, minimalYAML, "  type: stdin", "  type: stdin\n  timeout: soon"), "invalid duration"},
		{"duration not a scalar", replaced(t, minimalYAML, "  type: stdin", "  type: stdin\n  timeout: [1s]"), "cannot unmarshal"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Load(writePackage(t, test.yaml))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("Load error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestLoadRejectsFractionalIntegers(t *testing.T) {
	// Each case replaces one part of the minimal configuration.
	const stdin = "  type: stdin\n"
	// anchored defines &n in args, where any scalar is a valid string.
	const anchored = "  type: exec\n  command: x\n  args: [&n 1.5]\n"
	tests := []struct {
		name, old, new, want string
	}{
		{"version", "version: 1\n", "version: 1.9\n", "version: must be a whole number"},
		{"width", "width: 800", "width: 800.9", "render.width: must be a whole number"},
		{"height", "height: 480", "height: 480.5", "render.height: must be a whole number"},
		{"max_bytes", stdin, stdin + "  max_bytes: 1.5\n", "source.max_bytes: must be a whole number"},
		{"bit_depth", "format: png\n", "format: png\n  bit_depth: 2.7\n", "encode.bit_depth: must be a whole number"},
		{"zero fraction", "width: 800", "width: 800.0", "render.width: must be a whole number"},
		{"exponent", "width: 800", "width: 8e2", "render.width: must be a whole number"},
		{"explicit float tag", "width: 800", "width: !!float 800", "render.width: must be a whole number"},
		{"merged", "  width: 800\n", "  <<: {width: 800.9}\n", "render.width: must be a whole number"},
	}
	aliases := map[string][2]string{
		"render.width":     {"width: 800", "width: *n"},
		"render.height":    {"height: 480", "height: *n"},
		"encode.bit_depth": {"format: png\n", "format: png\n  bit_depth: *n\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Load(writePackage(t, replaced(t, minimalYAML, test.old, test.new)))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("Load error = %v, want it to contain %q", err, test.want)
			}
		})
	}
	for field, edit := range aliases {
		t.Run("alias "+field, func(t *testing.T) {
			yaml := replaced(t, replaced(t, minimalYAML, stdin, anchored), edit[0], edit[1])
			_, err := Load(writePackage(t, yaml))
			want := field + ": must be a whole number"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Load error = %v, want it to contain %q", err, want)
			}
		})
	}
	t.Run("alias source.max_bytes", func(t *testing.T) {
		yaml := replaced(t, minimalYAML, stdin, anchored+"  max_bytes: *n\n")
		_, err := Load(writePackage(t, yaml))
		if err == nil || !strings.Contains(err.Error(), "source.max_bytes: must be a whole number") {
			t.Errorf("Load error = %v", err)
		}
	})
	t.Run("alias version", func(t *testing.T) {
		yaml := replaced(t, minimalYAML, "version: 1\nname: weight\n", "name: &n 1.5\nversion: *n\n")
		_, err := Load(writePackage(t, yaml))
		if err == nil || !strings.Contains(err.Error(), "version: must be a whole number") {
			t.Errorf("Load error = %v", err)
		}
	})
}

func TestLoadStaysInsidePackage(t *testing.T) {
	outside := filepath.Join(writePackage(t, minimalYAML), fileName)
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, fileName)); err != nil {
		t.Fatal(err)
	}
	for name, packageDir := range map[string]string{
		"escaping symlink": dir,
		"no config":        t.TempDir(),
		"no package":       filepath.Join(dir, "missing"),
	} {
		if _, err := Load(packageDir); err == nil {
			t.Errorf("%s: Load succeeded", name)
		}
	}
}

func TestLoadCapsFileSize(t *testing.T) {
	// padded is the minimal configuration grown to size with one comment.
	padded := func(size int) string {
		return minimalYAML + "#" + strings.Repeat("x", size-len(minimalYAML)-1)
	}
	if _, err := Load(writePackage(t, padded(maxFileBytes))); err != nil {
		t.Errorf("Load at the cap: %v", err)
	}
	_, err := Load(writePackage(t, padded(maxFileBytes+1)))
	if err == nil || !strings.Contains(err.Error(), "larger than 65536 bytes") {
		t.Errorf("Load over the cap: error = %v", err)
	}
}

func TestLoadRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, fileName), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("Load error = %v", err)
	}
}

func TestExpandEnv(t *testing.T) {
	env := map[string]string{"HOME_DIR": "/home/u", "_x1": "y", "EMPTY": "", "NESTED": "${_x1}"}
	lookup := func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	}
	for in, want := range map[string]string{
		"":                  "",
		"plain":             "plain",
		"${HOME_DIR}/a":     "/home/u/a",
		"a-${_x1}${_x1}-b":  "a-yy-b",
		"[${EMPTY}]":        "[]",
		"${NESTED}":         "${_x1}",
		"$$":                "$",
		"$${HOME_DIR}":      "${HOME_DIR}",
		"$$${_x1}":          "$y",
		"$HOME_DIR cost $5": "$HOME_DIR cost $5",
		"trailing $":        "trailing $",
	} {
		got, err := ExpandEnv(in, lookup)
		if err != nil || got != want {
			t.Errorf("ExpandEnv(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"${UNSET}":     "UNSET is not set",
		"${HOME_DIR":   "unterminated",
		"${":           "unterminated",
		"${}":          "invalid variable name",
		"${1A}":        "invalid variable name",
		"${A-B}":       "invalid variable name",
		"${_x1:-none}": "invalid variable name",
	} {
		got, err := ExpandEnv(in, lookup)
		if got != "" || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ExpandEnv(%q) = %q, %v; want error containing %q", in, got, err, want)
		}
	}
}

func TestLoadRejectsInvalidConfig(t *testing.T) {
	// Each case replaces one part of the minimal configuration.
	const (
		source      = "  type: stdin\n"
		destination = "encode:"
	)
	transform := func(body string) string { return "transform:\n" + body + "render:\n" }
	dest := func(body string) string { return "destination:\n" + body + "encode:" }
	palette := `["#ffffff", "#aaaaaa", "#555555", "#000000"]`
	tests := []struct {
		name, old, new, want string
	}{
		{"missing version", "version: 1\n", "", "version: must be 1"},
		{"bad version", "version: 1\n", "version: 2\n", "version: must be 1"},
		{"missing name", "name: weight\n", "", "name: required"},
		{"empty name", "name: weight", `name: ""`, "name: required"},

		{"no source type", source, "  timeout: 1s\n", "source.type"},
		{"unknown source type", source, "  type: ftp\n", "source.type: must be file, stdin, exec or http"},
		{"http source without url", source, "  type: http\n", "source.url: required for type http"},
		{"file without path", source, "  type: file\n", "source.path: required"},
		{"file with command", source, "  type: file\n  path: a\n  command: x\n", "no command or args"},
		{"file with args", source, "  type: file\n  path: a\n  args: []\n", "no command or args"},
		{"stdin with path", source, source + "  path: a\n", "stdin takes no"},
		{"stdin with command", source, source + "  command: x\n", "stdin takes no"},
		{"stdin with args", source, source + "  args: [a]\n", "stdin takes no"},
		{"exec without command", source, "  type: exec\n", "source.command: required"},
		{"exec with path", source, "  type: exec\n  command: x\n  path: a\n", "exec takes no path"},
		{"source path escapes", source, "  type: file\n  path: ../escape\n", "source.path"},
		{"source path absolute", source, "  type: file\n  path: /etc/passwd\n", "source.path"},
		{"source path backslash", source, "  type: file\n  path: 'a\\..\\b'\n", "source.path"},
		{"source zero timeout", source, source + "  timeout: 0s\n", "source.timeout"},
		{"source negative timeout", source, source + "  timeout: -1s\n", "source.timeout"},
		{"zero max_bytes", source, source + "  max_bytes: 0\n", "source.max_bytes"},
		{"negative max_bytes", source, source + "  max_bytes: -1\n", "source.max_bytes"},

		{"bad transform type", "render:\n", transform("  type: lua\n"), "transform.type"},
		{"identity with file", "render:\n", transform("  file: a.jq\n"), "identity takes no"},
		{"identity with expr", "render:\n", transform("  type: identity\n  expr: .\n"), "identity takes no"},
		{"text with file", "render:\n", transform("  type: text\n  file: a.jq\n"), "text takes no"},
		{"text with expr", "render:\n", transform("  type: text\n  expr: .\n"), "text takes no"},
		{"jq with neither", "render:\n", transform("  type: jq\n"), "exactly one"},
		{"jq with both", "render:\n", transform("  type: jq\n  file: a.jq\n  expr: .\n"), "exactly one"},
		{"jq file escapes", "render:\n", transform("  type: jq\n  file: ../a.jq\n"), "transform.file"},
		{"transform zero timeout", "render:\n", transform("  timeout: 0s\n"), "transform.timeout"},

		{"bad render type", "type: html", "type: svg", "render.type"},
		{"bad backend", "backend: webengine", "backend: chrome", "render.backend"},
		{"no template", "  template: index.html\n", "", "render.template: required"},
		{"template is package", "template: index.html", "template: .", "render.template"},
		{"source path is package", source, "  type: file\n  path: .\n", "source.path"},
		{"jq file is package", "render:\n", transform("  type: jq\n  file: .\n"), "transform.file"},
		{"escaped dollar path escapes", source, "  type: file\n  path: ../$${x}\n", "source.path"},
		{"null arg", source, "  type: exec\n  command: x\n  args: [~, a]\n", "source.args[0]: must not be null"},
		{"empty arg entry", source, "  type: exec\n  command: x\n  args:\n    - a\n    -\n", "source.args[1]: must not be null"},
		{"aliased null arg", source, "  type: exec\n  command: &n ~\n  args: [*n]\n", "source.args[0]: must not be null"},
		{"aliased args with null", "name: weight\nsource:\n" + source, "name: weight\nsource:\n  <<: {args: [null]}\n  type: exec\n  command: x\n", "source.args[0]: must not be null"},
		{"null palette entry", palette, `[~, "#ffffff", "#aaaaaa", "#555555", "#000000"]`, "encode.palette[0]: must not be null"},
		{"template escapes", "template: index.html", "template: a/../../x.html", "render.template"},
		{"template absolute", "template: index.html", "template: /x.html", "render.template"},
		{"zero width", "width: 800", "width: 0", "render.width"},
		{"negative height", "height: 480", "height: -1", "render.height"},
		{"render zero timeout", "height: 480\n", "height: 480\n  timeout: 0s\n", "render.timeout"},

		{"bad format", "format: png", "format: jpeg", "encode.format"},
		{"bit depth 4", "format: png\n", "format: png\n  bit_depth: 4\n", "encode.bit_depth"},
		{"bit depth 0", "format: png\n", "format: png\n  bit_depth: 0\n", "encode.bit_depth"},
		{"three shades", palette, `["#ffffff", "#aaaaaa", "#000000"]`, "encode.palette"},
		{"not grey", palette, `["#ffffff", "#aaaaaa", "#ff0000", "#000000"]`, "not grey"},
		{"repeated shade", palette, `["#ffffff", "#aaaaaa", "#FFFFFF", "#000000"]`, "repeats a shade"},
		{"dithering", "format: png\n", "format: png\n  dithering: floyd\n", "encode.dithering"},
		{"overflow crop", "format: png\n", "format: png\n  overflow: crop\n", "encode.overflow"},

		{"destination without type", destination, dest("  path: a\n"), "destination.type"},
		{"unknown destination type", destination, dest("  type: ftp\n"), "destination.type: must be file, stdout or http"},
		{"http without url", destination, dest("  type: http\n"), "destination.url: required"},
		{"http with empty url", destination, dest("  type: http\n  url: \"\"\n"), "destination.url: required"},
		{"http with path", destination, dest("  type: http\n  url: https://example.invalid\n  path: a\n"), "http takes no path"},
		{"file with url", destination, dest("  type: file\n  path: a\n  url: https://example.invalid\n"), "file takes no url"},
		{"file with timeout", destination, dest("  type: file\n  path: a\n  timeout: 1s\n"), "file takes no url or timeout"},
		{"stdout with url", destination, dest("  type: stdout\n  url: https://example.invalid\n"), "stdout takes no path, url"},
		{"stdout with timeout", destination, dest("  type: stdout\n  timeout: 1s\n"), "stdout takes no path, url or timeout"},
		{"http zero timeout", destination, dest("  type: http\n  url: https://example.invalid\n  timeout: 0s\n"), "destination.timeout"},
		{"http negative timeout", destination, dest("  type: http\n  url: https://example.invalid\n  timeout: -1s\n"), "destination.timeout"},
		{"file destination without path", destination, dest("  type: file\n"), "destination.path"},
		{"stdout with path", destination, dest("  type: stdout\n  path: a\n"), "stdout takes no path"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Load(writePackage(t, replaced(t, minimalYAML, test.old, test.new)))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("Load error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestLoadAcceptsValidVariants(t *testing.T) {
	for name, edit := range map[string][2]string{
		// Variables stay unresolved, so an unset or malformed one loads.
		"source path variable":   {"type: stdin", "type: file\n  path: ${IMPRINT_UNSET}/../x"},
		"malformed variable":     {"type: stdin", "type: exec\n  command: \"${\""},
		"jq expr":                {"render:\n", "transform:\n  type: jq\n  expr: .\nrender:\n"},
		"text transform":         {"render:\n", "transform:\n  type: text\nrender:\n"},
		"stdout destination":     {"encode:", "destination:\n  type: stdout\nencode:"},
		"destination outside":    {"encode:", "destination:\n  type: file\n  path: /tmp/${IMPRINT_UNSET}.png\nencode:"},
		"explicit null sections": {"encode:", "transform:\ndestination:\nencode:"},
		"null max_bytes":         {"type: stdin", "type: stdin\n  max_bytes:"},
		"aliased integer":        {"width: 800\n  height: 480", "width: &n 800\n  height: *n"},
		"hex integer":            {"width: 800", "width: 0x320"},
		"null args":              {"type: stdin", "type: exec\n  command: x\n  args:"},
		"quoted null arg":        {"type: stdin", "type: exec\n  command: x\n  args: [\"null\", \"\"]"},
		"escaped dollar path":    {"type: stdin", "type: file\n  path: data/$${x}"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writePackage(t, replaced(t, minimalYAML, edit[0], edit[1]))); err != nil {
				t.Error(err)
			}
		})
	}
}

// badURLs are not http or https URLs with a host. Each holds "s3cret".
var badURLs = []string{
	"ftp://example.invalid/s3cret",
	"example.invalid/s3cret",
	"//example.invalid/s3cret",
	"/s3cret",
	"https:s3cret",
	"https:///s3cret",
	"https://:443/s3cret",
	"https://example.invalid:s3cret",
	"https://example.invalid/%zz-s3cret",
	"https://exa mple.invalid/s3cret",
	"https://example.invalid/s3cret ",
	"https://example.invalid/s3 cret/s3cret",
	"https://example.invalid/?k=s3cret value",
	"https://example.invalid/s3cret#a b",
	"https://example.invalid/s3cret\u00a0",
	"https://example.invalid:0/s3cret",
	"https://example.invalid:65536/s3cret",
	"https://example.invalid:0443/s3cret",
	"https://user:pw@example.invalid/s3cret",
	"https://evil@127.0.0.1/s3cret",
	`https://example.invalid\s3cret`,
	"https://example.invalid/s3cret#frag",
	"https://example.invalid/s3cret#",
	"https://example.invalid./s3cret",
	"https://example.invalid/s3cret\n",
	"https://example.invalid/s3cret\t",
}

// httpDestination returns the minimal configuration with an http destination
// made of the given lines.
func httpDestination(lines string) string {
	return minimalYAML + "destination:\n  type: http\n" + lines
}

func TestLoadKeepsHTTPDestination(t *testing.T) {
	for url, timeout := range map[string]*Duration{
		"http://example.invalid":                   nil,
		"HTTPS://example.invalid:8443/a?b=":        {2 * time.Second},
		"https://example.invalid:65535/a%20b":      nil,
		"${IMPRINT_UNSET}":                         nil,
		"https://example.invalid/${IMPRINT_UNSET}": nil,
		"${": nil,
	} {
		lines := "  url: '" + url + "'\n"
		if timeout != nil {
			lines += "  timeout: " + timeout.String() + "\n"
		}
		got, err := Load(writePackage(t, httpDestination(lines)))
		if err != nil {
			t.Errorf("%s: %v", url, err)
			continue
		}
		want := &DestinationConfig{Type: "http", URL: url, Timeout: timeout}
		if !reflect.DeepEqual(got.Destination, want) {
			t.Errorf("Destination = %+v, want %+v", got.Destination, want)
		}
	}
}

func TestLoadRejectsBadLiteralURL(t *testing.T) {
	for _, url := range badURLs {
		_, err := Load(writePackage(t, httpDestination("  url: '"+url+"'\n")))
		const want = "destination.url: must be an http or https URL with a host"
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: Load error = %v", url, err)
		}
	}
}

func TestExpandURL(t *testing.T) {
	lookup := func(value string) func(string) (string, bool) {
		return func(name string) (string, bool) { return value, name == "HOOK" }
	}
	destination := DestinationConfig{Type: "http", URL: "${HOOK}"}
	const good = "https://example.invalid/s3cret?k=$$"
	if got, err := destination.ExpandURL(lookup(good)); err != nil || got != good {
		t.Errorf("ExpandURL = %q, %v; want %q", got, err, good)
	}
	for _, bad := range append([]string{""}, badURLs...) {
		got, err := destination.ExpandURL(lookup(bad))
		if got != "" || err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("ExpandURL of %q = %q, %v; want an error without it", bad, got, err)
		}
	}
	for url, want := range map[string]string{
		"${UNSET}":                            "UNSET is not set",
		"https://example.invalid/${a-s3cret}": "invalid variable name",
		"https://example.invalid/${s3cret":    "unterminated",
	} {
		destination.URL = url
		got, err := destination.ExpandURL(lookup(good))
		if got != "" || err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("ExpandURL(%q) = %q, %v; want error containing %q", url, got, err, want)
		}
	}
}

func TestLoadErrorsDoNotRepeatURL(t *testing.T) {
	const url = "https://example.invalid/s3cret"
	const good = "  url: " + url + "\n"
	for name, yaml := range map[string]string{
		"url as type":            minimalYAML + "destination:\n  type: " + url + "\n",
		"url as timeout":         httpDestination(good + "  timeout: " + url + "\n"),
		"url as unit":            httpDestination(good + "  timeout: 1s3cret\n"),
		"url as destination":     minimalYAML + "destination: " + url + "\n",
		"url as key":             httpDestination("  " + url + ": x\n"),
		"schemeless url as key":  httpDestination("  example.invalid/s3cret: x\n"),
		"no space after url":     minimalYAML + "destination: {type: http, url:" + url + "}\n",
		"newline in key":         httpDestination("  \"https://example.invalid/\\ns3cret\": x\n"),
		"repeated key":           httpDestination("  " + url + ": x\n  " + url + ": y\n"),
		"repeated url":           httpDestination(good + good),
		"url list":               httpDestination("  url: [" + url + "]\n"),
		"url mapping":            httpDestination("  url: {" + url + ": x}\n"),
		"wrong tag":              httpDestination("  url: !!int " + url + "\n"),
		"wrong tag, mixed case":  httpDestination("  url: !!float HTTPS://example.invalid/s3cret\n"),
		"unknown alias":          httpDestination("  url: *" + url + "\n"),
		"unclosed quote":         httpDestination("  url: \"" + url + "\n"),
		"second document":        httpDestination(good) + "---\nurl: " + url + "\n",
		"url as integer setting": replaced(t, httpDestination(good), "width: 800", "width: "+url),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writePackage(t, yaml))
			if err == nil {
				t.Fatal("Load succeeded")
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("Load error repeats the URL: %v", err)
			}
		})
	}
}

func TestLoadRedactedErrorKeepsContext(t *testing.T) {
	const key = "  example.invalid/s3cret: x\n"
	line := strings.Count(httpDestination(""), "\n") + 1
	for lines, want := range map[string]string{
		key:       fmt.Sprintf("line %d: field [redacted]", line),
		key + key: fmt.Sprintf(`line %d: mapping key "[redacted]`, line+1),
	} {
		_, err := Load(writePackage(t, httpDestination(lines)))
		want = "pipeline.yaml: yaml: unmarshal errors:\n  " + want
		if err == nil || err.Error() != want {
			t.Errorf("Load error = %q, want %q", err, want)
		}
	}
}

func TestGreyPaletteKeepsOrder(t *testing.T) {
	got, err := EncodeConfig{Palette: []string{"#000000", "#555555", "#AaAaAa", "#ffffff"}}.GreyPalette()
	want := [4]color.Gray{{Y: 0x00}, {Y: 0x55}, {Y: 0xaa}, {Y: 0xff}}
	if err != nil || got != want {
		t.Errorf("GreyPalette = %v, %v; want %v", got, err, want)
	}
	for _, bad := range []string{"", "ffffff", "#fff", "#fffffff", "#ffffff00", "#gggggg", "##ffffff"} {
		_, err := EncodeConfig{Palette: []string{bad, "#555555", "#aaaaaa", "#000000"}}.GreyPalette()
		if err == nil {
			t.Errorf("GreyPalette accepted %q", bad)
		}
	}
}

func httpSourceYAML(lines string) string {
	return strings.Replace(minimalYAML, "  type: stdin\n", "  type: http\n"+lines, 1)
}

func TestLoadHTTPSourceDefaultsAndFull(t *testing.T) {
	t.Run("minimal defaults to GET", func(t *testing.T) {
		got, err := Load(writePackage(t, httpSourceYAML("  url: https://api.example.invalid/data\n")))
		if err != nil {
			t.Fatal(err)
		}
		want := SourceConfig{
			Type:    "http",
			URL:     "https://api.example.invalid/data",
			Method:  "GET",
			Timeout: &Duration{DefaultSourceTimeout},
		}
		if !reflect.DeepEqual(got.Source, want) {
			t.Errorf("Source = %+v, want %+v", got.Source, want)
		}
	})

	t.Run("form defaults to POST and keeps variables", func(t *testing.T) {
		yaml := httpSourceYAML(`  url: https://api.example.invalid/${ENDPOINT}
  headers:
    X-Token: ${TOKEN}
  query:
    user: ${USER_ID}
  form:
    action: ${ACTION}
`)
		got, err := Load(writePackage(t, yaml))
		if err != nil {
			t.Fatal(err)
		}
		want := SourceConfig{
			Type:    "http",
			URL:     "https://api.example.invalid/${ENDPOINT}",
			Method:  "POST",
			Headers: map[string]string{"X-Token": "${TOKEN}"},
			Query:   map[string]string{"user": "${USER_ID}"},
			Form:    map[string]string{"action": "${ACTION}"},
			Timeout: &Duration{DefaultSourceTimeout},
		}
		if !reflect.DeepEqual(got.Source, want) {
			t.Errorf("Source = %+v, want %+v", got.Source, want)
		}
	})

	t.Run("json defaults to POST", func(t *testing.T) {
		yaml := httpSourceYAML(`  url: https://api.example.invalid/query
  json:
    range: 7d
`)
		got, err := Load(writePackage(t, yaml))
		if err != nil {
			t.Fatal(err)
		}
		if got.Source.Method != "POST" {
			t.Errorf("Method = %q, want POST", got.Source.Method)
		}
		wantJSON := map[string]any{"range": "7d"}
		if !reflect.DeepEqual(got.Source.JSON, wantJSON) {
			t.Errorf("JSON = %#v, want %#v", got.Source.JSON, wantJSON)
		}
	})

	t.Run("full auth with defaults", func(t *testing.T) {
		yaml := httpSourceYAML(`  url: ${IMPRINT_UNSET}
  method: POST
  auth:
    type: oauth2
    name: withings_prod-1.0
    client_id: ${CLIENT_ID}
    client_secret: ${CLIENT_SECRET}
    authorize_url: https://auth.example.invalid/authorize
    token_url: https://auth.example.invalid/token
    scope: user.metrics
    token_params:
      action: requesttoken
    token_root: body
    authorize_params:
      prompt: login
`)
		got, err := Load(writePackage(t, yaml))
		if err != nil {
			t.Fatal(err)
		}
		wantAuth := &AuthConfig{
			Type:            "oauth2",
			Name:            "withings_prod-1.0",
			ClientID:        "${CLIENT_ID}",
			ClientSecret:    "${CLIENT_SECRET}",
			AuthorizeURL:    "https://auth.example.invalid/authorize",
			TokenURL:        "https://auth.example.invalid/token",
			RedirectURL:     defaultRedirectURL,
			Scope:           "user.metrics",
			TokenParams:     map[string]string{"action": "requesttoken"},
			TokenRoot:       "body",
			AuthorizeParams: map[string]string{"prompt": "login"},
			ClientAuth:      defaultClientAuth,
		}
		if !reflect.DeepEqual(got.Source.Auth, wantAuth) {
			t.Errorf("Auth = %+v, want %+v", got.Source.Auth, wantAuth)
		}
	})

	t.Run("loopback http and basic client auth with secret", func(t *testing.T) {
		for _, host := range []string{"localhost", "127.0.0.1", "[::1]"} {
			yaml := httpSourceYAML(fmt.Sprintf(`  url: http://%s:8080/data
  headers:
    X-Custom: ok
  auth:
    type: oauth2
    name: local
    client_id: cid
    client_secret: sec
    authorize_url: http://%s:8081/auth
    token_url: http://%s:8081/token
    redirect_url: http://%s:9000/cb
    client_auth: basic
`, host, host, host, host))
			got, err := Load(writePackage(t, yaml))
			if err != nil {
				t.Errorf("%s: Load error = %v", host, err)
				continue
			}
			if got.Source.Auth.ClientAuth != "basic" {
				t.Errorf("%s: ClientAuth = %q, want basic", host, got.Source.Auth.ClientAuth)
			}
		}
	})

	t.Run("authorization header allowed without auth", func(t *testing.T) {
		yaml := httpSourceYAML("  url: https://api.example.invalid/data\n  headers:\n    Authorization: Bearer ${TOKEN}\n")
		if _, err := Load(writePackage(t, yaml)); err != nil {
			t.Errorf("Load error = %v", err)
		}
	})
}

func TestLoadRejectsInvalidHTTPSource(t *testing.T) {
	const (
		goodURL  = "  url: https://api.example.invalid/data\n"
		goodAuth = "  auth:\n    type: oauth2\n    name: svc\n    client_id: cid\n    authorize_url: https://auth.example.invalid/a\n    token_url: https://auth.example.invalid/t\n"
	)
	tests := []struct {
		name, yaml, want string
	}{
		{"missing url", httpSourceYAML(""), "source.url: required for type http"},
		{"http with path", httpSourceYAML(goodURL + "  path: a\n"), "http takes no path, command or args"},
		{"http with command", httpSourceYAML(goodURL + "  command: x\n"), "http takes no path, command or args"},
		{"http with args", httpSourceYAML(goodURL + "  args: [a]\n"), "http takes no path, command or args"},
		{"file with url", replaced(t, minimalYAML, "  type: stdin\n", "  type: file\n  path: a\n"+goodURL), "file takes no http fields"},
		{"stdin with method", replaced(t, minimalYAML, "  type: stdin\n", "  type: stdin\n  method: GET\n"), "stdin takes no http fields"},
		{"stdin with headers", replaced(t, minimalYAML, "  type: stdin\n", "  type: stdin\n  headers: {a: b}\n"), "stdin takes no http fields"},
		{"stdin with query", replaced(t, minimalYAML, "  type: stdin\n", "  type: stdin\n  query: {a: b}\n"), "stdin takes no http fields"},
		{"stdin with form", replaced(t, minimalYAML, "  type: stdin\n", "  type: stdin\n  form: {a: b}\n"), "stdin takes no http fields"},
		{"stdin with json", replaced(t, minimalYAML, "  type: stdin\n", "  type: stdin\n  json: {}\n"), "stdin takes no http fields"},
		{"stdin with auth", replaced(t, minimalYAML, "  type: stdin\n", "  type: stdin\n"+goodAuth), "stdin takes no http fields"},
		{"exec with url", replaced(t, minimalYAML, "  type: stdin\n", "  type: exec\n  command: x\n"+goodURL), "exec takes no http fields"},
		{"bad method", httpSourceYAML(goodURL + "  method: PUT\n"), "source.method: must be GET or POST"},
		{"lowercase method", httpSourceYAML(goodURL + "  method: get\n"), "source.method: must be GET or POST"},
		{"form and json", httpSourceYAML(goodURL + "  form: {a: b}\n  json: {c: d}\n"), "form and json are mutually exclusive"},
		{"GET with form", httpSourceYAML(goodURL + "  method: GET\n  form: {a: b}\n"), "method: GET takes no form or json"},
		{"GET with json", httpSourceYAML(goodURL + "  method: GET\n  json: {a: b}\n"), "method: GET takes no form or json"},
		{"empty header name", httpSourceYAML(goodURL + "  headers:\n    \"\": v\n"), "headers: name must not be empty"},
		{"invalid header name space", httpSourceYAML(goodURL + "  headers:\n    \"X Bad\": v\n"), "valid HTTP header token"},
		{"invalid header name colon", httpSourceYAML(goodURL + "  headers:\n    \"X:Bad\": v\n"), "valid HTTP header token"},
		{"invalid header name crlf", httpSourceYAML(goodURL + "  headers:\n    \"X\\r\\nInjected\": v\n"), "valid HTTP header token"},
		{"header value crlf", httpSourceYAML(goodURL + "  headers:\n    X-Key: \"a\\r\\nb\"\n"), "CR, LF or NUL"},
		{"header value nul", httpSourceYAML(goodURL + "  headers:\n    X-Key: \"a\\x00b\"\n"), "CR, LF or NUL"},
		{"forbidden Host header", httpSourceYAML(goodURL + "  headers:\n    host: evil.invalid\n"), "host header is forbidden"},
		{"forbidden Content-Length header", httpSourceYAML(goodURL + "  headers:\n    Content-Length: \"0\"\n"), "Content-Length header is forbidden"},
		{"forbidden Transfer-Encoding header", httpSourceYAML(goodURL + "  headers:\n    Transfer-Encoding: chunked\n"), "Transfer-Encoding header is forbidden"},
		{"authorization with auth", httpSourceYAML(goodURL + "  headers:\n    authorization: Bearer x\n" + goodAuth), "Authorization must not be set with auth"},
		{"non-loopback http url", httpSourceYAML("  url: http://api.example.invalid/data\n"), "source.url: must be an https URL"},
		{"loopback ipv6 zone id url", httpSourceYAML("  url: http://[::1%25lo0]:8080/data\n"), "source.url: must be an https URL"},
		{"json non-string map key", httpSourceYAML(goodURL + "  json:\n    1: a\n"), "source.json: map keys must be strings"},
		{"json nested non-string map key", httpSourceYAML(goodURL + "  json:\n    a:\n      - true: b\n"), "source.json: map keys must be strings"},
		{"json NaN", httpSourceYAML(goodURL + "  json:\n    x: .nan\n"), "source.json: NaN and Inf are not valid JSON numbers"},
		{"json Inf", httpSourceYAML(goodURL + "  json:\n    x: .inf\n"), "source.json: NaN and Inf are not valid JSON numbers"},
		{"json neg Inf", httpSourceYAML(goodURL + "  json:\n    x: -.inf\n"), "source.json: NaN and Inf are not valid JSON numbers"},
		{"null header value", httpSourceYAML(goodURL + "  headers:\n    X-Key: ~\n"), "source.headers: value must not be null"},
		{"null query value", httpSourceYAML(goodURL + "  query:\n    k:\n"), "source.query: value must not be null"},
		{"null form value", httpSourceYAML(goodURL + "  form:\n    k: null\n"), "source.form: value must not be null"},
		{"null token_params value", httpSourceYAML(goodURL + goodAuth + "    token_params:\n      k: ~\n"), "source.auth.token_params: value must not be null"},
		{"null authorize_params value", httpSourceYAML(goodURL + goodAuth + "    authorize_params:\n      k: ~\n"), "source.auth.authorize_params: value must not be null"},
		{"auth bad type", httpSourceYAML(goodURL + replaced(t, goodAuth, "type: oauth2", "type: basic")), "auth.type: must be oauth2"},
		{"auth empty name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: \"\"")), "auth.name: must be a safe file name"},
		{"auth dot name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: \".\"")), "auth.name: must be a safe file name"},
		{"auth dotdot name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: \"..\"")), "auth.name: must be a safe file name"},
		{"auth embedded dotdot name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: \"a..b\"")), "auth.name: must be a safe file name"},
		{"auth trailing dot name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: \"a.\"")), "auth.name: must be a safe file name"},
		{"auth overlong name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: "+strings.Repeat("a", 65))), "auth.name: must be a safe file name"},
		{"auth slash name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: a/b")), "auth.name: must be a safe file name"},
		{"auth backslash name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: 'a\\b'")), "auth.name: must be a safe file name"},
		{"auth hidden name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: .hidden")), "auth.name: must be a safe file name"},
		{"auth dash name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: -svc")), "auth.name: must be a safe file name"},
		{"auth space name", httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: \"a b\"")), "auth.name: must be a safe file name"},
		{"auth missing client_id", httpSourceYAML(goodURL + replaced(t, goodAuth, "    client_id: cid\n", "")), "auth.client_id: required"},
		{"auth missing authorize_url", httpSourceYAML(goodURL + replaced(t, goodAuth, "    authorize_url: https://auth.example.invalid/a\n", "")), "auth.authorize_url: required"},
		{"auth http authorize_url", httpSourceYAML(goodURL + replaced(t, goodAuth, "https://auth.example.invalid/a", "http://auth.example.invalid/a")), "auth.authorize_url: must be an https URL"},
		{"auth var authorize_url", httpSourceYAML(goodURL + replaced(t, goodAuth, "https://auth.example.invalid/a", "${AUTH_URL}")), "auth.authorize_url: must not contain variable references"},
		{"auth prefixed var authorize_url", httpSourceYAML(goodURL + replaced(t, goodAuth, "https://auth.example.invalid/a", "https://auth.example.invalid/${AUTH_URL}")), "auth.authorize_url: must not contain variable references"},
		{"auth missing token_url", httpSourceYAML(goodURL + replaced(t, goodAuth, "    token_url: https://auth.example.invalid/t\n", "")), "auth.token_url: required"},
		{"auth http token_url", httpSourceYAML(goodURL + replaced(t, goodAuth, "https://auth.example.invalid/t", "http://auth.example.invalid/t")), "auth.token_url: must be an https URL"},
		{"auth var token_url", httpSourceYAML(goodURL + replaced(t, goodAuth, "https://auth.example.invalid/t", "${TOKEN_URL}")), "auth.token_url: must not contain variable references"},
		{"auth prefixed var token_url", httpSourceYAML(goodURL + replaced(t, goodAuth, "https://auth.example.invalid/t", "https://auth.example.invalid/${TOKEN_URL}")), "auth.token_url: must not contain variable references"},
		{"auth https redirect_url", httpSourceYAML(goodURL + goodAuth + "    redirect_url: https://127.0.0.1:9876/callback\n"), "auth.redirect_url: must be an http URL to a loopback host"},
		{"auth remote redirect_url", httpSourceYAML(goodURL + goodAuth + "    redirect_url: http://example.invalid:9876/callback\n"), "auth.redirect_url: must be an http URL to a loopback host"},
		{"auth redirect_url missing port", httpSourceYAML(goodURL + goodAuth + "    redirect_url: http://127.0.0.1/callback\n"), "auth.redirect_url: must be an http URL to a loopback host, with an explicit port"},
		{"auth var redirect_url", httpSourceYAML(goodURL + goodAuth + "    redirect_url: ${REDIRECT_URL}\n"), "auth.redirect_url: must not contain variable references"},
		{"auth prefixed var redirect_url", httpSourceYAML(goodURL + goodAuth + "    redirect_url: http://127.0.0.1:9876/${CB}\n"), "auth.redirect_url: must not contain variable references"},
		{"auth bad client_auth", httpSourceYAML(goodURL + goodAuth + "    client_auth: query\n"), "auth.client_auth: must be basic or body"},
		{"auth basic without secret", httpSourceYAML(goodURL + goodAuth + "    client_auth: basic\n"), "auth.client_auth: basic requires client_secret"},
		{"auth bad token_root leading dot", httpSourceYAML(goodURL + goodAuth + "    token_root: .body\n"), "auth.token_root: must be dot-separated non-empty segments"},
		{"auth bad token_root trailing dot", httpSourceYAML(goodURL + goodAuth + "    token_root: body.\n"), "auth.token_root: must be dot-separated non-empty segments"},
		{"auth bad token_root empty segment", httpSourceYAML(goodURL + goodAuth + "    token_root: a..b\n"), "auth.token_root: must be dot-separated non-empty segments"},
		{"auth reserved authorize_params", httpSourceYAML(goodURL + goodAuth + "    authorize_params:\n      code_challenge: x\n"), `auth.authorize_params: "code_challenge" is reserved`},
		{"auth reserved token_params", httpSourceYAML(goodURL + goodAuth + "    token_params:\n      refresh_token: x\n"), `auth.token_params: "refresh_token" is reserved`},
		{"auth pkce false without secret", httpSourceYAML(goodURL + goodAuth + "    pkce: false\n"), "auth.pkce: cannot be false without client_secret"},
		{"auth token_status_field without ok", httpSourceYAML(goodURL + goodAuth + "    token_status_field: status\n"), "auth.token_status_ok: required with token_status_field"},
		{"auth token_status_ok without field", httpSourceYAML(goodURL + goodAuth + "    token_status_ok: 0\n"), "auth.token_status_ok: requires token_status_field"},
		{"auth bad token_status_field", httpSourceYAML(goodURL + goodAuth + "    token_status_field: a..b\n    token_status_ok: 0\n"), "auth.token_status_field: must be dot-separated non-empty segments"},
		{"auth token_status_ok float", httpSourceYAML(goodURL + goodAuth + "    token_status_field: status\n    token_status_ok: 1.5\n"), "source.auth.token_status_ok: must be an integer, string or boolean"},
		{"auth token_status_ok null", httpSourceYAML(goodURL + goodAuth + "    token_status_field: status\n    token_status_ok: null\n"), "source.auth.token_status_ok: must be an integer, string or boolean"},
		{"auth token_status_ok map", httpSourceYAML(goodURL + goodAuth + "    token_status_field: status\n    token_status_ok: {a: 1}\n"), "source.auth.token_status_ok: must be an integer, string or boolean"},
		{"auth token_status_ok list", httpSourceYAML(goodURL + goodAuth + "    token_status_field: status\n    token_status_ok: [0]\n"), "source.auth.token_status_ok: must be an integer, string or boolean"},
		{"auth token_status_ok uint64 overflow", httpSourceYAML(goodURL + goodAuth + "    token_status_field: status\n    token_status_ok: 9223372036854775808\n"), "source.auth.token_status_ok: integer overflows int64"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Load(writePackage(t, test.yaml))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("Load error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestSourceExpandURL(t *testing.T) {
	lookup := func(value string) func(string) (string, bool) {
		return func(name string) (string, bool) { return value, name == "SRC" }
	}
	source := SourceConfig{Type: "http", URL: "${SRC}"}
	for _, good := range []string{
		"https://example.invalid/s3cret?k=$$",
		"http://127.0.0.1:8080/s3cret",
		"http://localhost/s3cret",
		"http://[::1]:8080/s3cret",
	} {
		if got, err := source.ExpandURL(lookup(good)); err != nil || got != good {
			t.Errorf("ExpandURL(%q) = %q, %v; want %q", good, got, err, good)
		}
	}
	for _, bad := range append([]string{"", "http://example.invalid/s3cret", "https://example.invalid/s3cret\x00"}, badURLs...) {
		got, err := source.ExpandURL(lookup(bad))
		if got != "" || err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("ExpandURL of %q = %q, %v; want an error without it", bad, got, err)
		}
	}
	for url, want := range map[string]string{
		"${UNSET}":                            "UNSET is not set",
		"https://example.invalid/${a-s3cret}": "invalid variable name",
		"https://example.invalid/${s3cret":    "unterminated",
	} {
		source.URL = url
		got, err := source.ExpandURL(lookup("https://example.invalid"))
		if got != "" || err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("ExpandURL(%q) = %q, %v; want error containing %q", url, got, err, want)
		}
	}
}

func TestLoadHTTPSourceErrorsDoNotEchoSecrets(t *testing.T) {
	const (
		secretURL = "https://example.invalid/s3cret"
		goodURL   = "  url: https://api.example.invalid/data\n"
		goodAuth  = "  auth:\n    type: oauth2\n    name: svc\n    client_id: cid\n    authorize_url: https://auth.example.invalid/a\n    token_url: https://auth.example.invalid/t\n"
	)
	for name, yaml := range map[string]string{
		"source type":               replaced(t, minimalYAML, "  type: stdin\n", "  type: s3cret\n"),
		"bad source url":            httpSourceYAML("  url: http://example.invalid/s3cret\n"),
		"bad method":                httpSourceYAML(goodURL + "  method: s3cret\n"),
		"null header value":         httpSourceYAML(goodURL + "  headers:\n    s3cret: ~\n"),
		"null query value":          httpSourceYAML(goodURL + "  query:\n    s3cret: ~\n"),
		"null form value":           httpSourceYAML(goodURL + "  form:\n    s3cret: ~\n"),
		"bad auth type":             httpSourceYAML(goodURL + replaced(t, goodAuth, "type: oauth2", "type: s3cret")),
		"bad auth name":             httpSourceYAML(goodURL + replaced(t, goodAuth, "name: svc", "name: /s3cret")),
		"bad authorize_url":         httpSourceYAML(goodURL + replaced(t, goodAuth, "https://auth.example.invalid/a", "http://example.invalid/s3cret")),
		"bad token_url":             httpSourceYAML(goodURL + replaced(t, goodAuth, "https://auth.example.invalid/t", "http://example.invalid/s3cret")),
		"bad redirect_url":          httpSourceYAML(goodURL + goodAuth + "    redirect_url: https://example.invalid/s3cret\n"),
		"bad client_auth":           httpSourceYAML(goodURL + goodAuth + "    client_auth: s3cret\n"),
		"null token_params":         httpSourceYAML(goodURL + goodAuth + "    token_params:\n      s3cret: ~\n"),
		"null authorize_params":     httpSourceYAML(goodURL + goodAuth + "    authorize_params:\n      s3cret: ~\n"),
		"url as auth scalar":        httpSourceYAML(goodURL + "  auth: " + secretURL + "\n"),
		"url in headers list":       httpSourceYAML(goodURL + "  headers: [" + secretURL + "]\n"),
		"url in query list":         httpSourceYAML(goodURL + "  query: [" + secretURL + "]\n"),
		"url in form list":          httpSourceYAML(goodURL + "  form: [" + secretURL + "]\n"),
		"url as auth client_id":     httpSourceYAML(goodURL + replaced(t, goodAuth, "client_id: cid", "client_id: ["+secretURL+"]")),
		"url as client_secret":      httpSourceYAML(goodURL + goodAuth + "    client_secret: [" + secretURL + "]\n"),
		"plain secret wrong type":   httpSourceYAML(goodURL + goodAuth + "    client_secret: !!int s3cret\n"),
		"plain secret in int field": replaced(t, minimalYAML, "width: 800", "width: s3cret"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writePackage(t, yaml))
			if err == nil {
				t.Fatal("Load succeeded")
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("Load error echoes secret: %v", err)
			}
		})
	}
}

func TestLoadAuthStatusAndPKCE(t *testing.T) {
	const (
		goodURL  = "  url: https://api.example.invalid/data\n"
		goodAuth = "  auth:\n    type: oauth2\n    name: svc\n    client_id: cid\n    client_secret: sec\n    authorize_url: https://auth.example.invalid/a\n    token_url: https://auth.example.invalid/t\n"
	)
	for name, tc := range map[string]struct {
		extra  string
		wantOK any
		pkce   bool
	}{
		"default pkce true": {"", nil, true},
		"pkce false":        {"    pkce: false\n", nil, false},
		"int status":        {"    token_status_field: body.status\n    token_status_ok: 0\n", int64(0), true},
		"string status":     {"    token_status_field: status\n    token_status_ok: \"0\"\n", "0", true},
		"bool status":       {"    token_status_field: ok\n    token_status_ok: true\n", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load(writePackage(t, httpSourceYAML(goodURL+goodAuth+tc.extra)))
			if err != nil {
				t.Fatalf("Load error = %v", err)
			}
			if got.Source.Auth.PKCEEnabled() != tc.pkce {
				t.Errorf("PKCEEnabled() = %v, want %v", got.Source.Auth.PKCEEnabled(), tc.pkce)
			}
			if !reflect.DeepEqual(got.Source.Auth.TokenStatusOK, tc.wantOK) {
				t.Errorf("TokenStatusOK = %#v (%T), want %#v (%T)", got.Source.Auth.TokenStatusOK, got.Source.Auth.TokenStatusOK, tc.wantOK, tc.wantOK)
			}
		})
	}
}

func TestSourceExpandHTTP(t *testing.T) {
	env := map[string]string{
		"BASE":  "https://api.example.invalid",
		"TOK":   "s3cret-tok",
		"USER":  "u1",
		"ACT":   "getmeas",
		"RANGE": "7d",
		"BAD":   "http://example.invalid/s3cret",
		"CRLF":  "ok\r\nInjected: 1",
	}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }

	src := SourceConfig{
		Type:    "http",
		URL:     "${BASE}/measure",
		Method:  "POST",
		Headers: map[string]string{"X-Token": "${TOK}"},
		Query:   map[string]string{"user": "${USER}"},
		Form:    map[string]string{"action": "${ACT}"},
		JSON: map[string]any{
			"range": "${RANGE}",
			"count": 3,
			"list":  []any{"${ACT}", map[string]any{"nested": "${USER}"}},
		},
		Auth: &AuthConfig{ClientID: "${UNEXPANDED}"},
	}

	got, err := src.ExpandHTTP(lookup)
	if err != nil {
		t.Fatalf("ExpandHTTP error = %v", err)
	}
	if got.URL != "https://api.example.invalid/measure" {
		t.Errorf("URL = %q", got.URL)
	}
	if got.Headers["X-Token"] != "s3cret-tok" || src.Headers["X-Token"] != "${TOK}" {
		t.Errorf("Headers = %v (orig %v)", got.Headers, src.Headers)
	}
	if got.Query["user"] != "u1" || src.Query["user"] != "${USER}" {
		t.Errorf("Query = %v (orig %v)", got.Query, src.Query)
	}
	if got.Form["action"] != "getmeas" || src.Form["action"] != "${ACT}" {
		t.Errorf("Form = %v (orig %v)", got.Form, src.Form)
	}
	wantJSON := map[string]any{
		"range": "7d",
		"count": 3,
		"list":  []any{"getmeas", map[string]any{"nested": "u1"}},
	}
	if !reflect.DeepEqual(got.JSON, wantJSON) {
		t.Errorf("JSON = %#v, want %#v", got.JSON, wantJSON)
	}
	if src.JSON.(map[string]any)["range"] != "${RANGE}" {
		t.Errorf("original JSON was mutated: %#v", src.JSON)
	}
	if got.Auth.ClientID != "${UNEXPANDED}" {
		t.Errorf("ExpandHTTP modified Auth.ClientID = %q", got.Auth.ClientID)
	}

	t.Run("rejects bad expanded URL without echo", func(t *testing.T) {
		bad := SourceConfig{Type: "http", URL: "${BAD}"}
		if _, err := bad.ExpandHTTP(lookup); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("ExpandHTTP error = %v, want error without secret", err)
		}
	})
	t.Run("rejects CRLF in expanded header", func(t *testing.T) {
		bad := SourceConfig{Type: "http", URL: "${BASE}/ok", Headers: map[string]string{"X-Test": "${CRLF}"}}
		if _, err := bad.ExpandHTTP(lookup); err == nil || !strings.Contains(err.Error(), "CR, LF or NUL") {
			t.Errorf("ExpandHTTP error = %v, want CR, LF or NUL error", err)
		}
	})
}

func TestAuthExpand(t *testing.T) {
	env := map[string]string{
		"CID":   "client-123",
		"CSEC":  "s3cret-val",
		"AP":    "consent",
		"TP":    "requesttoken",
		"EMPTY": "",
	}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }

	pkce := false
	auth := AuthConfig{
		Type:             "oauth2",
		Name:             "svc",
		ClientID:         "${CID}",
		ClientSecret:     "${CSEC}",
		AuthorizeURL:     "https://auth.example.invalid/${UNSET}",
		TokenURL:         "https://token.example.invalid/${UNSET}",
		RedirectURL:      "http://127.0.0.1:9876/${UNSET}",
		Scope:            "${UNSET}",
		TokenRoot:        "${UNSET}",
		TokenStatusField: "${UNSET}",
		TokenStatusOK:    "${UNSET}",
		AuthorizeParams:  map[string]string{"prompt": "${AP}"},
		TokenParams:      map[string]string{"action": "${TP}"},
		ClientAuth:       "basic",
		PKCE:             &pkce,
	}

	got, err := auth.Expand(lookup)
	if err != nil {
		t.Fatalf("Expand error = %v", err)
	}
	if got.ClientID != "client-123" || got.ClientSecret != "s3cret-val" {
		t.Errorf("credentials = %q / %q", got.ClientID, got.ClientSecret)
	}
	if got.AuthorizeParams["prompt"] != "consent" || auth.AuthorizeParams["prompt"] != "${AP}" {
		t.Errorf("AuthorizeParams = %v (orig %v)", got.AuthorizeParams, auth.AuthorizeParams)
	}
	if got.TokenParams["action"] != "requesttoken" || auth.TokenParams["action"] != "${TP}" {
		t.Errorf("TokenParams = %v (orig %v)", got.TokenParams, auth.TokenParams)
	}
	if got.Scope != "${UNSET}" || got.AuthorizeURL != "https://auth.example.invalid/${UNSET}" || got.TokenURL != "https://token.example.invalid/${UNSET}" {
		t.Errorf("static fields were expanded: %+v", got)
	}

	t.Run("rejects empty expanded secret for basic auth", func(t *testing.T) {
		a := AuthConfig{ClientID: "c", ClientSecret: "${EMPTY}", ClientAuth: "basic"}
		if _, err := a.Expand(lookup); err == nil || !strings.Contains(err.Error(), "basic requires client_secret") {
			t.Errorf("Expand error = %v", err)
		}
	})
	t.Run("rejects empty expanded secret for pkce false", func(t *testing.T) {
		f := false
		a := AuthConfig{ClientID: "c", ClientSecret: "${EMPTY}", ClientAuth: "body", PKCE: &f}
		if _, err := a.Expand(lookup); err == nil || !strings.Contains(err.Error(), "pkce: cannot be false without client_secret") {
			t.Errorf("Expand error = %v", err)
		}
	})
}

func TestAuthReservedParamsCaseInsensitive(t *testing.T) {
	base := AuthConfig{
		Type:         "oauth2",
		Name:         "svc",
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthorizeURL: "https://auth.example.invalid/authorize",
		TokenURL:     "https://token.example.invalid/token",
		RedirectURL:  "http://127.0.0.1:9876/callback",
		ClientAuth:   "basic",
	}

	auth := base
	auth.AuthorizeParams = map[string]string{"CLIENT_ID": "override"}
	if err := auth.validate(); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("authorize_params CLIENT_ID err = %v, want reserved error", err)
	}

	tok := base
	tok.TokenParams = map[string]string{"Grant_Type": "override"}
	if err := tok.validate(); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("token_params Grant_Type err = %v, want reserved error", err)
	}
}

func TestIsLoopbackHostRejectsIPv4MappedIPv6(t *testing.T) {
	if isLoopbackHost("::ffff:127.0.0.1") {
		t.Fatal("isLoopbackHost accepted ::ffff:127.0.0.1")
	}
	if !isLoopbackHost("127.0.0.1") || !isLoopbackHost("::1") || !isLoopbackHost("localhost") {
		t.Fatal("isLoopbackHost rejected valid loopback host")
	}
}
