package source

import (
	"context"
	"fmt"
	"os"
	"syscall"
)

// File reads a regular file inside a content package.
type File struct {
	Root     string // package root directory
	Path     string // relative to Root; may not leave it, even through a symlink
	MaxBytes int64  // zero means DefaultMaxBytes
}

var _ Source = File{}

// Fetch returns the whole file.
func (f File) Fetch(ctx context.Context) ([]byte, error) {
	data, err := f.read(ctx)
	if err != nil {
		return nil, fmt.Errorf("file source %q: %w", f.Path, err)
	}
	return data, nil
}

func (f File) read(ctx context.Context) ([]byte, error) {
	limit, err := sizeLimit(f.MaxBytes)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// os.Root refuses absolute paths, ".." and symlinks that leave the root.
	root, err := os.OpenRoot(f.Root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Without O_NONBLOCK, opening a FIFO waits for a writer and ignores ctx.
	file, err := root.OpenFile(f.Path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file (%s)", info.Mode().Type())
	}
	return readBounded(ctx, file, limit)
}
