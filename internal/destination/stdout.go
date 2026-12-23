package destination

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/mikelorant/imprint/internal/encode"
)

// Stdout writes artifacts, and nothing else, to standard output.
type Stdout struct {
	// Writer replaces os.Stdout when set.
	Writer io.Writer
}

// Deliver writes the artifact's bytes unchanged.
func (s Stdout) Deliver(ctx context.Context, artifact encode.Artifact) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("deliver to stdout: %w", err)
	}
	w := s.Writer
	if w == nil {
		w = os.Stdout
	}
	if _, err := w.Write(artifact.Bytes); err != nil {
		return fmt.Errorf("deliver to stdout: %w", err)
	}
	return nil
}
