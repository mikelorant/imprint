//go:build unix

package compose

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO with no writer must be refused rather than waited on.
func TestNewHTMLTemplateRefusesFIFO(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewHTMLTemplate(root, "pipe", true, time.Second, nil); err == nil {
		t.Error("no error")
	}
}
