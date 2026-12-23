package destination

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func TestStdoutDeliverWritesArtifactBytes(t *testing.T) {
	var out bytes.Buffer

	if err := (Stdout{Writer: &out}).Deliver(context.Background(), artifact); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if !bytes.Equal(out.Bytes(), artifact.Bytes) {
		t.Errorf("wrote %q, want %q", out.Bytes(), artifact.Bytes)
	}
}

func TestStdoutDeliverReportsWriteError(t *testing.T) {
	reader, writer := io.Pipe()
	_ = reader.Close()

	err := Stdout{Writer: writer}.Deliver(context.Background(), artifact)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("error = %v, want io.ErrClosedPipe", err)
	}
}

func TestStdoutDeliverHonoursContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer

	err := Stdout{Writer: &out}.Deliver(ctx, artifact)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if out.Len() != 0 {
		t.Errorf("wrote %d bytes after cancellation", out.Len())
	}
}
