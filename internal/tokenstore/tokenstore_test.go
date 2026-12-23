//go:build unix

package tokenstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	testOrigin   = "https://api.example.com"
	testTokenURL = "https://auth.example.com/oauth/token"
	testSecret   = "rt_super_secret_token_value_987654"
)

func testRecord(token string) Record {
	return Record{
		RefreshToken: token,
		APIOrigin:    testOrigin,
		TokenURL:     testTokenURL,
	}
}

func newTempStore(t *testing.T, name string) *Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "imprint")
	s, err := NewAt(dir, name)
	if err != nil {
		t.Fatalf("NewAt: %v", err)
	}
	return s
}

func TestDefaultDir(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	xdg := filepath.Join(t.TempDir(), "xdg-state")

	t.Run("absolute XDG_STATE_HOME", func(t *testing.T) {
		t.Setenv("HOME", home)
		t.Setenv("XDG_STATE_HOME", xdg)
		got, err := DefaultDir()
		if err != nil {
			t.Fatalf("DefaultDir: %v", err)
		}
		want := filepath.Join(xdg, "imprint")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("empty XDG_STATE_HOME falls back to HOME/.local/state", func(t *testing.T) {
		t.Setenv("HOME", home)
		t.Setenv("XDG_STATE_HOME", "")
		got, err := DefaultDir()
		if err != nil {
			t.Fatalf("DefaultDir: %v", err)
		}
		want := filepath.Join(home, ".local", "state", "imprint")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("relative XDG_STATE_HOME is ignored", func(t *testing.T) {
		t.Setenv("HOME", home)
		t.Setenv("XDG_STATE_HOME", "relative/state")
		got, err := DefaultDir()
		if err != nil {
			t.Fatalf("DefaultDir: %v", err)
		}
		want := filepath.Join(home, ".local", "state", "imprint")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("missing or relative HOME errors when XDG_STATE_HOME is unusable", func(t *testing.T) {
		for _, badHome := range []string{"", "relative/home"} {
			t.Setenv("HOME", badHome)
			t.Setenv("XDG_STATE_HOME", "relative/state")
			if _, err := DefaultDir(); err == nil {
				t.Fatalf("HOME=%q: expected error, got nil", badHome)
			}
		}
	})
}

func TestValidateName(t *testing.T) {
	valid := []string{"default", "a", "Z9", "api-1.prod_v2", strings.Repeat("a", maxNameLength)}
	for _, name := range valid {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) unexpected error: %v", name, err)
		}
	}

	invalid := []string{
		"",
		".",
		"..",
		"../secret",
		"a/b",
		`a\b`,
		"-leading",
		".hidden",
		"_leading",
		"with space",
		"bad$char",
		"null\x00byte",
		strings.Repeat("a", maxNameLength+1),
	}
	for _, name := range invalid {
		err := ValidateName(name)
		if !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidateName(%q) = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestEndpointNormalizationAndCheck(t *testing.T) {
	origin, err := NormalizeOrigin("HTTPS://API.Example.COM:443/")
	if err != nil {
		t.Fatalf("NormalizeOrigin: %v", err)
	}
	if origin != testOrigin {
		t.Fatalf("origin = %q, want %q", origin, testOrigin)
	}

	httpOrigin, err := NormalizeOrigin("http://Example.COM:80")
	if err != nil {
		t.Fatalf("NormalizeOrigin http: %v", err)
	}
	if httpOrigin != "http://example.com" {
		t.Fatalf("httpOrigin = %q, want %q", httpOrigin, "http://example.com")
	}

	ipv6Origin, err := NormalizeOrigin("https://[::1]:443")
	if err != nil {
		t.Fatalf("NormalizeOrigin ipv6: %v", err)
	}
	if ipv6Origin != "https://[::1]" {
		t.Fatalf("ipv6Origin = %q, want %q", ipv6Origin, "https://[::1]")
	}

	trailingDotOrigin, err := NormalizeOrigin("HTTPS://API.Example.COM.:443/")
	if err != nil {
		t.Fatalf("NormalizeOrigin trailing dot: %v", err)
	}
	if trailingDotOrigin != testOrigin {
		t.Fatalf("trailingDotOrigin = %q, want %q", trailingDotOrigin, testOrigin)
	}

	tokenURL, err := NormalizeTokenURL("HTTPS://AUTH.Example.COM.:443/oauth/token?x=1")
	if err != nil {
		t.Fatalf("NormalizeTokenURL: %v", err)
	}
	if tokenURL != "https://auth.example.com/oauth/token?x=1" {
		t.Fatalf("tokenURL = %q, want %q", tokenURL, "https://auth.example.com/oauth/token?x=1")
	}

	rec := testRecord(testSecret)
	if err := rec.CheckEndpoint("https://API.EXAMPLE.COM.:443", "HTTPS://AUTH.EXAMPLE.COM.:443/oauth/token"); err != nil {
		t.Fatalf("CheckEndpoint matching normalized values: %v", err)
	}

	if err := rec.CheckEndpoint("http://api.example.com", testTokenURL); !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("different scheme: err = %v, want ErrOriginMismatch", err)
	}
	if err := rec.CheckEndpoint("https://api.example.com:8443", testTokenURL); !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("different port: err = %v, want ErrOriginMismatch", err)
	}
	if err := rec.CheckEndpoint("https://evil.example.com", testTokenURL); !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("different host: err = %v, want ErrOriginMismatch", err)
	}
	if err := rec.CheckEndpoint(testOrigin, "https://auth.example.com/oauth/other"); !errors.Is(err, ErrTokenURLMismatch) {
		t.Fatalf("different token URL: err = %v, want ErrTokenURLMismatch", err)
	}

	secretRec := Record{
		RefreshToken: testSecret,
		APIOrigin:    testOrigin,
		TokenURL:     "https://auth.example.com/tok/STORED_SECRET_PATH?key=STORED_SECRET_QUERY",
	}
	err = secretRec.CheckEndpoint(testOrigin, "https://evil.example.com/tok/WANT_SECRET_PATH?key=WANT_SECRET_QUERY")
	if !errors.Is(err, ErrTokenURLMismatch) {
		t.Fatalf("different token origin: err = %v, want ErrTokenURLMismatch", err)
	}
	for _, secret := range []string{"STORED_SECRET_PATH", "STORED_SECRET_QUERY", "WANT_SECRET_PATH", "WANT_SECRET_QUERY"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("CheckEndpoint error leaked %q: %v", secret, err)
		}
	}
	err = secretRec.CheckEndpoint(testOrigin, "https://auth.example.com/tok/OTHER_SECRET_PATH?key=OTHER_SECRET_QUERY")
	if !errors.Is(err, ErrTokenURLMismatch) {
		t.Fatalf("same origin different token path/query: err = %v, want ErrTokenURLMismatch", err)
	}
	for _, secret := range []string{"STORED_SECRET_PATH", "STORED_SECRET_QUERY", "OTHER_SECRET_PATH", "OTHER_SECRET_QUERY"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("CheckEndpoint error leaked %q: %v", secret, err)
		}
	}

	badOrigins := []string{
		"",
		"https://.",
		"ftp://api.example.com",
		"https://api.example.com/v1",
		"https://api.example.com?a=1",
		"https://api.example.com#frag",
		"https://user:pass@api.example.com",
	}
	for _, raw := range badOrigins {
		if _, err := NormalizeOrigin(raw); err == nil {
			t.Errorf("NormalizeOrigin(%q) expected error, got nil", raw)
		}
	}

	badTokenURLs := []string{
		"",
		"https:///oauth/token",
		"https://./oauth/token",
		"ftp://auth.example.com/oauth/token",
		"https://user:pass@auth.example.com/oauth/token",
		"https://auth.example.com/oauth/token#frag",
	}
	for _, raw := range badTokenURLs {
		if _, err := NormalizeTokenURL(raw); err == nil {
			t.Errorf("NormalizeTokenURL(%q) expected error, got nil", raw)
		}
	}
}

func TestRecordRedactsToken(t *testing.T) {
	now := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	rec := Record{
		RefreshToken: testSecret,
		APIOrigin:    testOrigin,
		TokenURL:     testTokenURL,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	for _, formatted := range []string{
		rec.String(),
		rec.GoString(),
		fmt.Sprintf("%s", rec),
		fmt.Sprintf("%v", rec),
		fmt.Sprintf("%+v", rec),
		fmt.Sprintf("%#v", rec),
	} {
		if strings.Contains(formatted, testSecret) {
			t.Fatalf("formatted record leaked refresh token: %q", formatted)
		}
		if !strings.Contains(formatted, "[redacted]") {
			t.Fatalf("formatted record missing [redacted]: %q", formatted)
		}
	}
}

func TestSaveLoadUpdateAndPermissions(t *testing.T) {
	ctx := context.Background()
	s := newTempStore(t, "oauth")
	t0 := time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC)
	t1 := t0.Add(10 * time.Minute)
	s.now = func() time.Time { return t0 }

	// Load on missing dir returns ErrNotFound and does not create the dir.
	if _, err := s.Load(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Load missing dir: err = %v, want ErrNotFound", err)
	}
	if _, err := os.Lstat(s.dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Load should not create state dir, stat err = %v", err)
	}

	if err := s.Save(ctx, testRecord(testSecret)); err != nil {
		t.Fatalf("Save: %v", err)
	}

	dirInfo, err := os.Lstat(s.dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %04o, want 0700", dirInfo.Mode().Perm())
	}

	fileInfo, err := os.Lstat(s.Path())
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %04o, want 0600", fileInfo.Mode().Perm())
	}

	entries, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp-") {
			t.Fatalf("leftover temp file found: %s", entry.Name())
		}
	}

	loaded, err := s.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.RefreshToken != testSecret || !loaded.CreatedAt.Equal(t0) || !loaded.UpdatedAt.Equal(t0) {
		t.Fatalf("unexpected loaded record: token match=%v created=%v updated=%v",
			loaded.RefreshToken == testSecret, loaded.CreatedAt, loaded.UpdatedAt)
	}

	s.now = func() time.Time { return t1 }
	updated, err := s.Update(ctx, func(_ context.Context, cur Record) (Record, error) {
		cur.RefreshToken = "rt_rotated_token_value"
		return cur, nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.RefreshToken != "rt_rotated_token_value" {
		t.Fatalf("updated token = %q, want rotated", updated.RefreshToken)
	}
	if !updated.CreatedAt.Equal(t0) {
		t.Fatalf("CreatedAt changed: got %v, want %v", updated.CreatedAt, t0)
	}
	if !updated.UpdatedAt.Equal(t1) {
		t.Fatalf("UpdatedAt = %v, want %v", updated.UpdatedAt, t1)
	}
}

func TestRefusesUnsafeFilesAndDirectories(t *testing.T) {
	ctx := context.Background()

	t.Run("loose directory permissions", func(t *testing.T) {
		s := newTempStore(t, "oauth")
		if err := os.MkdirAll(s.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(s.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Load(ctx); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("Load loose dir: err = %v, want ErrUnsafeFile", err)
		}
		if err := s.Save(ctx, testRecord(testSecret)); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("Save loose dir: err = %v, want ErrUnsafeFile", err)
		}
	})

	t.Run("state directory symlink", func(t *testing.T) {
		root := t.TempDir()
		realDir := filepath.Join(root, "real")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "link")
		if err := os.Symlink(realDir, link); err != nil {
			t.Fatal(err)
		}
		s, err := NewAt(link, "oauth")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Load(ctx); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("Load symlink dir: err = %v, want ErrUnsafeFile", err)
		}
		if err := s.Save(ctx, testRecord(testSecret)); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("Save symlink dir: err = %v, want ErrUnsafeFile", err)
		}
		info, err := os.Lstat(realDir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("symlink target dir mode = %04o, want 0755 (unchanged)", info.Mode().Perm())
		}
	})

	t.Run("loose token file permissions", func(t *testing.T) {
		s := newTempStore(t, "oauth")
		if err := s.Save(ctx, testRecord(testSecret)); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(s.Path(), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Load(ctx); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("Load loose file: err = %v, want ErrUnsafeFile", err)
		}
	})

	t.Run("token file symlink", func(t *testing.T) {
		s := newTempStore(t, "oauth")
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "target.json")
		if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, s.Path()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Load(ctx); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("Load symlink file: err = %v, want ErrUnsafeFile", err)
		}
		if err := s.Save(ctx, testRecord(testSecret)); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("Save symlink file: err = %v, want ErrUnsafeFile", err)
		}
	})

	t.Run("lock file symlink", func(t *testing.T) {
		s := newTempStore(t, "oauth")
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "target.lock")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, s.LockPath()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Load(ctx); !errors.Is(err, ErrUnsafeFile) {
			t.Fatalf("Load symlink lock: err = %v, want ErrUnsafeFile", err)
		}
	})

	t.Run("FIFO token file does not block", func(t *testing.T) {
		s := newTempStore(t, "oauth")
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(s.Path(), 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := s.Load(ctx)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, ErrUnsafeFile) {
				t.Fatalf("Load FIFO: err = %v, want ErrUnsafeFile", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Load blocked on FIFO")
		}
	})
}

func TestBoundedReadAndInvalidJSONNoLeak(t *testing.T) {
	ctx := context.Background()
	s := newTempStore(t, "oauth")
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}

	oversized := make([]byte, MaxRecordBytes+1)
	for i := range oversized {
		oversized[i] = 'a'
	}
	if err := os.WriteFile(s.Path(), oversized, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(ctx); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized Load: err = %v, want ErrTooLarge", err)
	}

	corrupt := `{"refresh_token":"` + testSecret + `", "broken`
	if err := os.WriteFile(s.Path(), []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.Load(ctx)
	if err == nil {
		t.Fatal("expected error for corrupt JSON")
	}
	if strings.Contains(err.Error(), testSecret) {
		t.Fatalf("corrupt JSON error leaked refresh token: %v", err)
	}

	unknown := `{"refresh_token":"` + testSecret + `","api_origin":"` + testOrigin + `","token_url":"` + testTokenURL + `","extra":1}`
	if err := os.WriteFile(s.Path(), []byte(unknown), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(ctx); err == nil || strings.Contains(err.Error(), testSecret) {
		t.Fatalf("unknown field Load: err = %v", err)
	}
}

func TestInterProcessLockAndCancellation(t *testing.T) {
	s := newTempStore(t, "oauth")
	if err := s.Save(context.Background(), testRecord("0")); err != nil {
		t.Fatal(err)
	}

	// Start a child process that acquires the exclusive flock and holds it
	// until we close its stdin pipe.
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldLock$")
	cmd.Env = append(os.Environ(), "TOKENSTORE_LOCK_HELPER=1", "TOKENSTORE_LOCK_PATH="+s.LockPath())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	ready := make([]byte, 1)
	if _, err := stdout.Read(ready); err != nil {
		t.Fatalf("waiting for lock helper: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	_, err = s.Load(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Load while child holds flock: err = %v, want DeadlineExceeded", err)
	}

	// Releasing the child unblocks subsequent updates.
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("lock helper failed: %v", err)
	}

	// Verify Update serializes concurrent load-modify-save calls.
	const workers = 6
	errs := make(chan error, workers)
	for range workers {
		go func() {
			_, uerr := s.Update(context.Background(), func(_ context.Context, cur Record) (Record, error) {
				n, err := strconv.Atoi(cur.RefreshToken)
				if err != nil {
					return Record{}, err
				}
				time.Sleep(5 * time.Millisecond)
				cur.RefreshToken = strconv.Itoa(n + 1)
				return cur, nil
			})
			errs <- uerr
		}()
	}
	for range workers {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent Update error: %v", err)
		}
	}
	final, err := s.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if final.RefreshToken != strconv.Itoa(workers) {
		t.Fatalf("final counter = %q, want %d (lost update)", final.RefreshToken, workers)
	}
}

func TestUpdatePersistsRotatedTokenWhenContextCancelled(t *testing.T) {
	s := newTempStore(t, "oauth")
	if err := s.Save(context.Background(), testRecord("rt_old")); err != nil {
		t.Fatalf("Save: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	updated, err := s.Update(ctx, func(_ context.Context, cur Record) (Record, error) {
		cancel()
		cur.RefreshToken = "rt_rotated"
		return cur, nil
	})
	if err != nil {
		t.Fatalf("Update after callback cancelled ctx: %v", err)
	}
	if updated.RefreshToken != "rt_rotated" {
		t.Fatalf("updated token = %q, want rt_rotated", updated.RefreshToken)
	}

	loaded, err := s.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.RefreshToken != "rt_rotated" {
		t.Fatalf("loaded token = %q, want rt_rotated", loaded.RefreshToken)
	}
}

func TestAcquireLockRetriesAfterReplacement(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "imprint")
	if err := os.MkdirAll(dir, dirMode); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "oauth.lock")

	fdA, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, fileMode)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fdA) }()
	if err := syscall.Flock(fdA, syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct {
		unlock func() error
		err    error
	}, 1)
	go func() {
		unlock, err := acquireLock(ctx, lockPath)
		done <- struct {
			unlock func() error
			err    error
		}{unlock: unlock, err: err}
	}()

	// Replace lockPath with a new locked inode before releasing inode A.
	time.Sleep(25 * time.Millisecond)
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	fdB, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, fileMode)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fdB) }()
	if err := syscall.Flock(fdB, syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	// Releasing inode A must not let acquireLock proceed while inode B is locked.
	if err := syscall.Flock(fdA, syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if res.unlock != nil {
			_ = res.unlock()
		}
		t.Fatalf("acquireLock returned while replacement lock inode was held (err=%v)", res.err)
	case <-time.After(100 * time.Millisecond):
	}

	// Releasing inode B allows acquireLock to succeed on the current inode.
	if err := syscall.Flock(fdB, syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("acquireLock after releasing replacement lock: %v", res.err)
		}
		if err := res.unlock(); err != nil {
			t.Fatalf("unlock: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("acquireLock timed out after releasing replacement lock")
	}
}

func TestRestrictiveUmaskCreatesLockFile0600(t *testing.T) {
	ctx := context.Background()
	s := newTempStore(t, "oauth")
	if err := os.MkdirAll(s.dir, dirMode); err != nil {
		t.Fatal(err)
	}

	old := syscall.Umask(0o200)
	defer syscall.Umask(old)

	if err := s.Save(ctx, testRecord(testSecret)); err != nil {
		t.Fatalf("Save under umask 0200: %v", err)
	}
	info, err := os.Lstat(s.LockPath())
	if err != nil {
		t.Fatalf("stat lock file: %v", err)
	}
	if info.Mode().Perm() != fileMode {
		t.Fatalf("lock file mode = %04o, want %04o", info.Mode().Perm(), fileMode)
	}
	if _, err := s.Load(ctx); err != nil {
		t.Fatalf("Load after Save under umask 0200: %v", err)
	}
}

func TestHelperHoldLock(t *testing.T) {
	if os.Getenv("TOKENSTORE_LOCK_HELPER") != "1" {
		t.Skip("helper process only")
	}
	lockPath := os.Getenv("TOKENSTORE_LOCK_PATH")
	fd, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, fileMode)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer func() { _ = syscall.Close(fd) }()
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		t.Fatalf("flock: %v", err)
	}
	if _, err := os.Stdout.Write([]byte("1")); err != nil {
		t.Fatalf("signal ready: %v", err)
	}
	buf := make([]byte, 1)
	_, _ = os.Stdin.Read(buf)
}
