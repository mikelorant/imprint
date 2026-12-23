package destination

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mikelorant/imprint/internal/encode"
)

var artifact = encode.Artifact{Bytes: []byte("\x89PNG\x00new"), MIME: encode.MIMEPNG}

// cancelledAfterWrite reports cancellation from its second Err call, which File
// makes after writing the temporary file and before renaming it.
type cancelledAfterWrite struct {
	context.Context
	calls int
}

func (c *cancelledAfterWrite) Err() error {
	c.calls++
	if c.calls > 1 {
		return context.Canceled
	}
	return nil
}

// checkDir asserts that dir holds exactly the named entries, so no temporary
// file is left behind.
func checkDir(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("directory holds %q, want %q", got, want)
	}
}

func checkFile(t *testing.T, path, want string, mode fs.FileMode) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("contents = %q, want %q", got, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != mode {
		t.Errorf("mode = %v, want %v", info.Mode().Perm(), mode)
	}
}

func writeOld(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFileDeliverCreatesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.png")

	if err := (File{Path: path}).Deliver(context.Background(), artifact); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	checkFile(t, path, string(artifact.Bytes), 0o644)
	checkDir(t, dir, "out.png")
}

func TestFileDeliverReplacesFileKeepingMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.png")
	writeOld(t, path)

	if err := (File{Path: path}).Deliver(context.Background(), artifact); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	checkFile(t, path, string(artifact.Bytes), 0o600)
	checkDir(t, dir, "out.png")
}

func TestFileDeliverKeepsExistingFileWhenCancelled(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
	}{
		{"before writing", cancelled},
		{"before renaming", &cancelledAfterWrite{Context: context.Background()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "out.png")
			writeOld(t, path)

			err := File{Path: path}.Deliver(tt.ctx, artifact)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v, want context.Canceled", err)
			}
			checkFile(t, path, "old", 0o600)
			checkDir(t, dir, "out.png")
		})
	}
}

func TestFileDeliverKeepsExistingFileInReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "out.png")
	writeOld(t, path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	err := File{Path: path}.Deliver(context.Background(), artifact)
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("error = %v, want a permission error", err)
	}
	checkFile(t, path, "old", 0o600)
	checkDir(t, dir, "out.png")
}

func TestFileDeliverRemovesTemporaryFileWhenRenameFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.png")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := (File{Path: path}).Deliver(context.Background(), artifact); err == nil {
		t.Error("Deliver over a directory succeeded")
	}
	checkDir(t, dir, "out.png")
}

func TestFileDeliverCreatesMissingDirectories(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing", "nested")
	path := filepath.Join(dir, "out.png")

	if err := (File{Path: path}).Deliver(context.Background(), artifact); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	checkFile(t, path, string(artifact.Bytes), 0o644)
	checkDir(t, dir, "out.png")
}
