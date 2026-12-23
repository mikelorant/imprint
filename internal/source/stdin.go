package source

import (
	"context"
	"fmt"
	"io"
	"os"
)

// Stdin reads standard input to EOF.
type Stdin struct {
	Reader   io.Reader // nil means os.Stdin
	MaxBytes int64     // zero means DefaultMaxBytes
}

var _ Source = Stdin{}

// Fetch consumes the reader. When ctx ends during a blocked read, Fetch returns
// at once but leaves that read running until the reader yields, so the reader
// must not be used again.
func (s Stdin) Fetch(ctx context.Context) ([]byte, error) {
	data, err := s.read(ctx)
	if err != nil {
		return nil, fmt.Errorf("stdin source: %w", err)
	}
	return data, nil
}

func (s Stdin) read(ctx context.Context) ([]byte, error) {
	limit, err := sizeLimit(s.MaxBytes)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := s.Reader
	if r == nil {
		r = os.Stdin
	}

	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		data, err := readBounded(ctx, r, limit)
		done <- result{data, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-done:
		return res.data, res.err
	}
}
