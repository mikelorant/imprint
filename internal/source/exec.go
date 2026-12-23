package source

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	// waitDelay is how long Exec waits for the output pipes to close once the
	// command has exited or been killed. A grandchild can hold them open.
	waitDelay = time.Second
	// stderrExcerptBytes bounds the stderr quoted in a failed command's error.
	stderrExcerptBytes = 2 << 10
)

// Exec runs a command and reads its standard output. The command gets the
// caller's environment and no standard input. No shell interprets it.
type Exec struct {
	Root     string   // package root, and the command's working directory
	Command  string   // looked up on PATH; with a path separator, relative to Root
	Args     []string // passed through verbatim
	MaxBytes int64    // limit on stdout; zero means DefaultMaxBytes
}

var _ Source = Exec{}

// Fetch runs the command to completion, killing it when ctx ends. Processes the
// command itself started are not killed.
func (e Exec) Fetch(ctx context.Context) ([]byte, error) {
	data, err := e.run(ctx)
	if err != nil {
		// Args are left out because they may carry credentials.
		return nil, fmt.Errorf("exec source %q: %w", e.Command, err)
	}
	return data, nil
}

func (e Exec) run(ctx context.Context) ([]byte, error) {
	limit, err := sizeLimit(e.MaxBytes)
	if err != nil {
		return nil, err
	}
	// An empty Dir would silently run in the invoking shell's directory.
	if e.Root == "" {
		return nil, errors.New("no package root")
	}

	runCtx, kill := context.WithCancel(ctx)
	defer kill()
	stdout := &limitedBuffer{limit: limit, overflow: kill}
	stderr := &tailBuffer{limit: stderrExcerptBytes}

	cmd := exec.CommandContext(runCtx, e.Command, e.Args...)
	cmd.Dir = e.Root
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	err = cmd.Run()

	// Both checks come before err, which only says the process was killed.
	if stdout.overflowed {
		return nil, tooLarge(limit)
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if excerpt := stderr.excerpt(); excerpt != "" {
			return nil, fmt.Errorf("%w: stderr: %q", err, excerpt)
		}
		return nil, err
	}
	return stdout.data, nil
}

// limitedBuffer collects up to limit bytes. The first write past that calls
// overflow, and the excess is discarded.
type limitedBuffer struct {
	data       []byte
	limit      int64
	overflow   func()
	overflowed bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if !b.overflowed && int64(len(p)) > b.limit-int64(len(b.data)) {
		b.overflowed = true
		b.overflow()
	}
	if !b.overflowed {
		b.data = append(b.data, p...)
	}
	return len(p), nil
}

// tailBuffer keeps the last limit bytes written, where a failing command
// usually says why.
type tailBuffer struct {
	data      []byte
	limit     int
	truncated bool
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > b.limit {
		p = p[len(p)-b.limit:]
		b.truncated = true
	}
	if drop := len(b.data) + len(p) - b.limit; drop > 0 {
		b.data = b.data[:copy(b.data, b.data[drop:])]
		b.truncated = true
	}
	b.data = append(b.data, p...)
	return n, nil
}

func (b *tailBuffer) excerpt() string {
	s := strings.TrimSpace(strings.ToValidUTF8(string(b.data), "\uFFFD"))
	if s != "" && b.truncated {
		s = "..." + s
	}
	return s
}
