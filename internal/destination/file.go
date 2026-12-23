// Package destination delivers encoded artifacts.
package destination

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/mikelorant/imprint/internal/encode"
)

// File writes artifacts to Path, replacing it atomically: Path holds either its
// previous contents or the whole artifact.
type File struct {
	Path string
}

// Deliver writes a temporary file beside Path and renames it over Path. A
// replaced file keeps its permissions; a new one is created with mode 0644.
func (f File) Deliver(ctx context.Context, artifact encode.Artifact) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("deliver to file %q: %w", f.Path, err)
		}
	}()

	if err := ctx.Err(); err != nil {
		return err
	}

	mode := fs.FileMode(0o644)
	info, err := os.Stat(f.Path)
	switch {
	case err == nil:
		mode = info.Mode().Perm()
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}

	if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
		return err
	}

	// The temporary file shares Path's directory so the rename cannot cross
	// filesystems.
	tmp, err := os.CreateTemp(filepath.Dir(f.Path), "."+filepath.Base(f.Path)+".tmp-*")
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		if !renamed {
			// Close fails harmlessly if the file is already closed.
			_ = tmp.Close()
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()

	if _, err := tmp.Write(artifact.Bytes); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), f.Path); err != nil {
		return err
	}
	renamed = true
	return nil
}
