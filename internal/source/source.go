// Package source acquires the raw bytes a content package is built from. It
// does not decode them.
package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
)

// Source fetches one input document.
type Source interface {
	Fetch(context.Context) ([]byte, error)
}

// DefaultMaxBytes is the input size limit of a source whose MaxBytes is zero.
const DefaultMaxBytes = 10 << 20

// ErrTooLarge reports input over a source's size limit. A source never returns
// truncated input instead.
var ErrTooLarge = errors.New("input exceeds size limit")

// sizeLimit resolves a source's MaxBytes field.
func sizeLimit(maxBytes int64) (int64, error) {
	switch {
	case maxBytes < 0:
		return 0, fmt.Errorf("negative size limit %d", maxBytes)
	case maxBytes == 0:
		return DefaultMaxBytes, nil
	}
	return maxBytes, nil
}

func tooLarge(limit int64) error {
	return fmt.Errorf("%w of %d bytes", ErrTooLarge, limit)
}

// readBounded reads r to EOF, failing if it holds more than limit bytes. It
// checks ctx between reads, so it cannot interrupt a read that is blocked.
func readBounded(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	// One byte past the limit tells an over-limit input from one that fits.
	probe := limit
	if probe < math.MaxInt64 {
		probe++
	}
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx, r}, probe))
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, tooLarge(limit)
	}
	return data, nil
}

// contextReader stops reading once its context is done.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
