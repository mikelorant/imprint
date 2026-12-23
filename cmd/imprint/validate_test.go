package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const minimalValidYAML = `version: 1
name: sample
source:
  type: file
  path: data.json
transform:
  type: jq
  file: transform.jq
render:
  type: html
  backend: webengine
  template: index.html
  width: 800
  height: 480
encode:
  format: png
  palette:
    - "#ffffff"
    - "#aaaaaa"
    - "#555555"
    - "#000000"
`

func writePackageFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func makeValidPackage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writePackageFile(t, dir, "pipeline.yaml", minimalValidYAML)
	writePackageFile(t, dir, "data.json", `{"ok": true}`)
	writePackageFile(t, dir, "transform.jq", `.`)
	writePackageFile(t, dir, "index.html", `<!doctype html><script>window.data = {{ .Data }};</script>`)
	return dir
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := execute(context.Background(), args, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestValidateValidPackage(t *testing.T) {
	dir := makeValidPackage(t)
	code, stdout, stderr := runCLI(t, "validate", dir)
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitOK, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
}

func TestValidateVerboseLogsToStderrOnly(t *testing.T) {
	dir := makeValidPackage(t)
	code, stdout, stderr := runCLI(t, "-v", "validate", dir)
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitOK, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "level=DEBUG") {
		t.Fatalf("stderr = %q, want DEBUG log line", stderr)
	}
}

func TestValidateNoEnvExpansionOrExec(t *testing.T) {
	t.Run("unset source path and destination url", func(t *testing.T) {
		dir := t.TempDir()
		writePackageFile(t, dir, "pipeline.yaml", `version: 1
name: deferred
source:
  type: file
  path: ${UNSET_DATA_PATH}
transform:
  type: identity
render:
  type: html
  backend: webengine
  template: index.html
  width: 800
  height: 480
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
destination:
  type: http
  url: ${UNSET_WEBHOOK_URL}
`)
		writePackageFile(t, dir, "index.html", `<!doctype html><body>ok</body>`)

		code, stdout, stderr := runCLI(t, "validate", dir)
		if code != exitOK {
			t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitOK, stderr)
		}
		if stdout != "" || stderr != "" {
			t.Fatalf("stdout=%q stderr=%q, want both empty", stdout, stderr)
		}
	})

	t.Run("exec source is not invoked", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "ran")
		writePackageFile(t, dir, "pipeline.yaml", `version: 1
name: exec-pkg
source:
  type: exec
  command: touch
  args: ["`+marker+`"]
transform:
  type: jq
  expr: "."
render:
  type: html
  backend: webengine
  template: index.html
  width: 800
  height: 480
encode:
  format: png
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
`)
		writePackageFile(t, dir, "index.html", `<!doctype html><body>ok</body>`)

		code, stdout, stderr := runCLI(t, "validate", dir)
		if code != exitOK {
			t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitOK, stderr)
		}
		if stdout != "" || stderr != "" {
			t.Fatalf("stdout=%q stderr=%q, want both empty", stdout, stderr)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("exec source ran during validate: stat %s err=%v", marker, err)
		}
	})
}

func TestValidateErrors(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(t *testing.T) string
		wantErr string
	}{
		{
			name: "missing config",
			setup: func(t *testing.T) string {
				return t.TempDir()
			},
			wantErr: "config:",
		},
		{
			name: "invalid config version",
			setup: func(t *testing.T) string {
				dir := makeValidPackage(t)
				writePackageFile(t, dir, "pipeline.yaml", strings.Replace(minimalValidYAML, "version: 1", "version: 2", 1))
				return dir
			},
			wantErr: "config:",
		},
		{
			name: "missing static source file",
			setup: func(t *testing.T) string {
				dir := makeValidPackage(t)
				if err := os.Remove(filepath.Join(dir, "data.json")); err != nil {
					t.Fatal(err)
				}
				return dir
			},
			wantErr: "source:",
		},
		{
			name: "missing jq file",
			setup: func(t *testing.T) string {
				dir := makeValidPackage(t)
				if err := os.Remove(filepath.Join(dir, "transform.jq")); err != nil {
					t.Fatal(err)
				}
				return dir
			},
			wantErr: "transform:",
		},
		{
			name: "invalid jq file",
			setup: func(t *testing.T) string {
				dir := makeValidPackage(t)
				writePackageFile(t, dir, "transform.jq", `.foo | [`)
				return dir
			},
			wantErr: "transform:",
		},
		{
			name: "invalid jq expr",
			setup: func(t *testing.T) string {
				dir := makeValidPackage(t)
				cfg := strings.Replace(minimalValidYAML, "file: transform.jq", `expr: "if then"`, 1)
				writePackageFile(t, dir, "pipeline.yaml", cfg)
				return dir
			},
			wantErr: "transform:",
		},
		{
			name: "missing template",
			setup: func(t *testing.T) string {
				dir := makeValidPackage(t)
				if err := os.Remove(filepath.Join(dir, "index.html")); err != nil {
					t.Fatal(err)
				}
				return dir
			},
			wantErr: "compose:",
		},
		{
			name: "invalid template syntax",
			setup: func(t *testing.T) string {
				dir := makeValidPackage(t)
				writePackageFile(t, dir, "index.html", `{{ .Data `)
				return dir
			},
			wantErr: "compose:",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := tc.setup(t)
			code, stdout, stderr := runCLI(t, "validate", dir)
			if code != exitError {
				t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitError, stderr)
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, tc.wantErr) {
				t.Fatalf("stderr = %q, want substring %q", stderr, tc.wantErr)
			}
		})
	}
}

func TestValidateRejectsWrongArgsAndUnknownCommand(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "no package arg", args: []string{"validate"}},
		{name: "too many package args", args: []string{"validate", "a", "b"}},
		{name: "unknown command", args: []string{"unknown"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, tc.args...)
			if code != exitError {
				t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitError, stderr)
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want empty", stdout)
			}
			if stderr == "" {
				t.Fatalf("stderr is empty, want error message")
			}
		})
	}
}
