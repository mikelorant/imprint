package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// helperEnv turns the test binary into the command under test.
const helperEnv = "IMPRINT_SOURCE_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		os.Exit(helper(os.Args[1], os.Args[2:]))
	}
	os.Exit(m.Run())
}

// helper is the body of the helper process.
func helper(mode string, args []string) int {
	switch mode {
	case "args":
		fmt.Printf("%q", args)
	case "cat":
		data, err := os.ReadFile(args[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		os.Stdout.Write(data)
	case "stdin":
		n, err := io.Copy(io.Discard, os.Stdin)
		fmt.Print(n, err)
	case "fail":
		fmt.Print("partial output")
		fmt.Fprint(os.Stderr, strings.Repeat("noise\n", 10_000), "the reason\n")
		return 3
	case "flood":
		// Never exits, so only the size limit can stop it.
		chunk := []byte(strings.Repeat("x", 4096))
		for {
			if _, err := os.Stdout.Write(chunk); err != nil {
				time.Sleep(time.Minute)
			}
		}
	case "hang":
		writePID(args[0], os.Getpid())
		time.Sleep(time.Minute)
	case "spawn-exit", "spawn-hang":
		// Leave a grandchild holding stdout and stderr open.
		child := exec.Command(os.Args[0], "hang", args[0])
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Print("output")
		if mode == "spawn-hang" {
			time.Sleep(time.Minute)
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown mode", mode)
		return 2
	}
	return 0
}

func writePID(path string, pid int) {
	// Rename, so a reader never sees a partly written number.
	if err := os.WriteFile(path+".tmp", []byte(strconv.Itoa(pid)), 0o600); err != nil {
		panic(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		panic(err)
	}
}

// helperSource runs the test binary as a helper in a fresh package root.
func helperSource(t *testing.T, args ...string) Exec {
	t.Helper()
	t.Setenv(helperEnv, "1")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Exec{Root: t.TempDir(), Command: self, Args: args}
}

// killOnCleanup kills the process that recorded its ID at pidPath, if any.
func killOnCleanup(t *testing.T, pidPath string) {
	t.Cleanup(func() {
		data, err := os.ReadFile(pidPath)
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil {
			return
		}
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
}

func TestExecFetchPassesArgsWithoutShell(t *testing.T) {
	data, err := helperSource(t, "args", "a b", "$HOME", "*", "; false").Fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), `["a b" "$HOME" "*" "; false"]`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestExecFetchRunsInRoot(t *testing.T) {
	e := helperSource(t, "cat", "input.json")
	writeFile(t, filepath.Join(e.Root, "input.json"), "from the root")

	data, err := e.Fetch(t.Context())
	if err != nil || string(data) != "from the root" {
		t.Errorf("got %q, %v", data, err)
	}

	// A command with a path is found from the root too.
	symlink(t, e.Command, filepath.Join(e.Root, "helper"))
	e.Command = "./helper"
	data, err = e.Fetch(t.Context())
	if err != nil || string(data) != "from the root" {
		t.Errorf("relative command: got %q, %v", data, err)
	}
}

func TestExecFetchHasNoStdin(t *testing.T) {
	data, err := helperSource(t, "stdin").Fetch(t.Context())
	if err != nil || string(data) != "0 <nil>" {
		t.Errorf("got %q, %v", data, err)
	}
}

func TestExecFetchFailure(t *testing.T) {
	t.Setenv("IMPRINT_SOURCE_SECRET", "hunter2")
	e := helperSource(t, "fail", "--token=swordfish")

	data, err := e.Fetch(t.Context())
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || data != nil {
		t.Fatalf("got %q, %v; want exit status 3", data, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, `the reason`) {
		t.Errorf("error lacks the end of stderr: %s", msg)
	}
	if len(msg) > 2*stderrExcerptBytes {
		t.Errorf("error is %d bytes", len(msg))
	}
	for _, leak := range []string{"hunter2", "swordfish", helperEnv} {
		if strings.Contains(msg, leak) {
			t.Errorf("error contains %q", leak)
		}
	}
}

func TestExecFetchSizeLimit(t *testing.T) {
	e := helperSource(t, "args", "abc") // prints ["abc"], 7 bytes
	e.MaxBytes = 7
	if data, err := e.Fetch(t.Context()); err != nil || len(data) != 7 {
		t.Errorf("at limit: got %q, %v", data, err)
	}
	e.MaxBytes = 6
	if data, err := e.Fetch(t.Context()); !errors.Is(err, ErrTooLarge) || data != nil {
		t.Errorf("over limit: got %q, %v", data, err)
	}
}

func TestExecFetchKillsCommandOverLimit(t *testing.T) {
	e := helperSource(t, "flood")
	e.MaxBytes = 1 << 10
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	data, err := e.Fetch(ctx)
	if !errors.Is(err, ErrTooLarge) || data != nil {
		t.Errorf("got %d bytes, %v; want ErrTooLarge", len(data), err)
	}
	if ctx.Err() != nil {
		t.Error("command ran until the deadline")
	}
}

func TestExecFetchTimeout(t *testing.T) {
	for _, mode := range []string{"hang", "spawn-hang"} {
		t.Run(mode, func(t *testing.T) {
			pidPath := filepath.Join(t.TempDir(), "pid")
			e := helperSource(t, mode, pidPath)
			killOnCleanup(t, pidPath)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			start := time.Now()
			data, err := e.Fetch(ctx)
			if !errors.Is(err, context.DeadlineExceeded) || data != nil {
				t.Errorf("got %q, %v; want DeadlineExceeded", data, err)
			}
			// The helpers live for a minute unless something cuts them off.
			if elapsed := time.Since(start); elapsed > 20*time.Second {
				t.Errorf("took %s", elapsed)
			}
		})
	}
}

// Output is incomplete if something still holds the pipe, so it is an error
// even though the command succeeded.
func TestExecFetchGrandchildHoldsPipes(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "pid")
	e := helperSource(t, "spawn-exit", pidPath)
	killOnCleanup(t, pidPath)

	data, err := e.Fetch(t.Context())
	if !errors.Is(err, exec.ErrWaitDelay) || data != nil {
		t.Errorf("got %q, %v; want ErrWaitDelay", data, err)
	}
}

func TestExecFetchCannotStart(t *testing.T) {
	ok := helperSource(t, "args")
	for name, e := range map[string]Exec{
		"missing command": {Root: ok.Root, Command: "imprint-no-such-command"},
		"missing root":    {Root: filepath.Join(ok.Root, "nope"), Command: ok.Command},
		"no root":         {Command: ok.Command, Args: ok.Args},
		"negative limit":  {Root: ok.Root, Command: ok.Command, Args: ok.Args, MaxBytes: -1},
	} {
		if data, err := e.Fetch(t.Context()); err == nil || data != nil {
			t.Errorf("%s: got %q, %v", name, data, err)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ok.Fetch(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: got %v", err)
	}
}

func TestTailBuffer(t *testing.T) {
	for _, tc := range []struct {
		writes []string
		want   string
	}{
		{[]string{"ab", "cd"}, "abcd"},
		{[]string{"abc", "de"}, "...bcde"},
		{[]string{"a", "bcdefg"}, "...defg"},
		{[]string{" \n"}, ""},
	} {
		b := &tailBuffer{limit: 4}
		for _, w := range tc.writes {
			if n, err := b.Write([]byte(w)); n != len(w) || err != nil {
				t.Fatalf("Write(%q) = %d, %v", w, n, err)
			}
		}
		if got := b.excerpt(); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.writes, got, tc.want)
		}
	}
}
