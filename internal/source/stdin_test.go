package source

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestStdinFetch(t *testing.T) {
	data, err := Stdin{Reader: strings.NewReader("12345"), MaxBytes: 5}.Fetch(t.Context())
	if err != nil || string(data) != "12345" {
		t.Errorf("got %q, %v", data, err)
	}
}

func TestStdinFetchSizeLimit(t *testing.T) {
	data, err := Stdin{Reader: strings.NewReader("12345"), MaxBytes: 4}.Fetch(t.Context())
	if !errors.Is(err, ErrTooLarge) || data != nil {
		t.Errorf("got %q, %v; want ErrTooLarge", data, err)
	}
}

func TestStdinFetchReadError(t *testing.T) {
	broken := errors.New("broken")
	data, err := Stdin{Reader: iotest.ErrReader(broken)}.Fetch(t.Context())
	if !errors.Is(err, broken) || data != nil {
		t.Errorf("got %q, %v", data, err)
	}
}

// cancellingReader cancels a context from inside Read, then stays blocked.
type cancellingReader struct {
	cancel  context.CancelFunc
	release <-chan struct{}
}

func (r cancellingReader) Read([]byte) (int, error) {
	r.cancel()
	<-r.release
	return 0, io.EOF
}

func TestStdinFetchCancelledWhileBlocked(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	data, err := Stdin{Reader: cancellingReader{cancel, release}}.Fetch(ctx)
	if !errors.Is(err, context.Canceled) || data != nil {
		t.Errorf("got %q, %v; want context.Canceled", data, err)
	}
}
