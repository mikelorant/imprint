//go:build unix

package source

import (
	"path/filepath"
	"syscall"
	"testing"
)

// A FIFO with no writer must be refused rather than waited on.
func TestFileFetchRefusesFIFO(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (File{Root: root, Path: "pipe"}).Fetch(t.Context()); err == nil {
		t.Error("no error")
	}
}
