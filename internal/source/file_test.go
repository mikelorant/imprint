package source

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// packageRoot builds a package directory with a secret file beside it.
func packageRoot(t *testing.T) (root, secret string) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, "package")
	secret = filepath.Join(base, "secret.json")
	writeFile(t, filepath.Join(root, "fixtures", "input.json"), "not decoded {")
	writeFile(t, secret, "secret")
	return root, secret
}

func TestFileFetch(t *testing.T) {
	root, _ := packageRoot(t)
	symlink(t, "fixtures/input.json", filepath.Join(root, "inside.json"))

	for _, path := range []string{"fixtures/input.json", "inside.json"} {
		data, err := File{Root: root, Path: path}.Fetch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := string(data); got != "not decoded {" {
			t.Errorf("%s: got %q", path, got)
		}
	}
}

func TestFileFetchRefusesEscape(t *testing.T) {
	root, secret := packageRoot(t)
	symlink(t, "../secret.json", filepath.Join(root, "relative-link"))
	symlink(t, secret, filepath.Join(root, "absolute-link"))
	symlink(t, "..", filepath.Join(root, "parent"))

	for _, path := range []string{
		"../secret.json",
		"fixtures/../../secret.json",
		secret,
		"relative-link",
		"absolute-link",
		"parent/secret.json",
	} {
		data, err := File{Root: root, Path: path}.Fetch(t.Context())
		if err == nil || data != nil {
			t.Errorf("%s: got %q, %v; want refusal", path, data, err)
		}
	}
}

func TestFileFetchSizeLimit(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "five"), "12345")
	writeFile(t, filepath.Join(root, "huge"), strings.Repeat("x", DefaultMaxBytes+1))

	data, err := File{Root: root, Path: "five", MaxBytes: 5}.Fetch(t.Context())
	if err != nil || string(data) != "12345" {
		t.Errorf("at limit: got %q, %v", data, err)
	}
	for _, f := range []File{
		{Root: root, Path: "five", MaxBytes: 4},
		{Root: root, Path: "huge"},
	} {
		data, err := f.Fetch(t.Context())
		if !errors.Is(err, ErrTooLarge) || data != nil {
			t.Errorf("%s: got %d bytes, %v; want ErrTooLarge", f.Path, len(data), err)
		}
	}
	if _, err := (File{Root: root, Path: "five", MaxBytes: -1}).Fetch(t.Context()); err == nil {
		t.Error("negative limit: no error")
	}
}

func TestFileFetchErrors(t *testing.T) {
	root, _ := packageRoot(t)

	_, err := File{Root: root, Path: "missing.json"}.Fetch(t.Context())
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "missing.json") {
		t.Errorf("missing file: got %v", err)
	}
	for _, f := range []File{
		{Root: root, Path: "fixtures"},
		{Root: root, Path: ""},
		{Root: "", Path: "fixtures/input.json"},
	} {
		if _, err := f.Fetch(t.Context()); err == nil {
			t.Errorf("root %q path %q: no error", f.Root, f.Path)
		}
	}
}

func TestFileFetchCancelled(t *testing.T) {
	root, _ := packageRoot(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := File{Root: root, Path: "fixtures/input.json"}.Fetch(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
}
