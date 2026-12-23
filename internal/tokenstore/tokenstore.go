//go:build unix

package tokenstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	dirMode  = 0o700
	fileMode = 0o600
	appDir   = "imprint"
	// MaxRecordBytes bounds token file reads.
	MaxRecordBytes = 64 << 10
	maxNameLength  = 128
)

var (
	// ErrNotFound reports that no token record file exists yet.
	ErrNotFound = fmt.Errorf("tokenstore: token record %w", fs.ErrNotExist)
	// ErrInvalidName reports a store name that is empty, too long, or unsafe.
	ErrInvalidName = errors.New("tokenstore: invalid store name")
	// ErrUnsafeFile reports a symlink, non-regular file, or overly permissive
	// file or directory mode.
	ErrUnsafeFile = errors.New("tokenstore: unsafe file or directory")
	// ErrTooLarge reports a token record file exceeding MaxRecordBytes.
	ErrTooLarge = errors.New("tokenstore: token record exceeds size limit")
)

// Store reads and writes a single OAuth refresh token record inside Dir.
type Store struct {
	dir  string
	name string
	now  func() time.Time
}

// DefaultDir returns $XDG_STATE_HOME/imprint when XDG_STATE_HOME is set to an
// absolute path, or $HOME/.local/state/imprint otherwise (including on macOS).
// A relative XDG_STATE_HOME is ignored.
func DefaultDir() (string, error) {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, appDir), nil
	}
	home := os.Getenv("HOME")
	if home == "" || !filepath.IsAbs(home) {
		return "", errors.New("tokenstore: HOME must be set to an absolute path")
	}
	return filepath.Join(home, ".local", "state", appDir), nil
}

// ValidateName checks that name is a safe single filename component with no
// traversal or special characters.
func ValidateName(name string) error {
	if name == "" || len(name) > maxNameLength {
		return fmt.Errorf("%w: must be 1-%d characters", ErrInvalidName, maxNameLength)
	}
	if !isNameStart(name[0]) {
		return fmt.Errorf("%w: must start with an ASCII letter or digit", ErrInvalidName)
	}
	for i := 1; i < len(name); i++ {
		if !isNameChar(name[i]) {
			return fmt.Errorf("%w: contains disallowed character", ErrInvalidName)
		}
	}
	return nil
}

func isNameStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isNameChar(b byte) bool {
	return isNameStart(b) || b == '.' || b == '_' || b == '-'
}

// New returns a Store at DefaultDir()/<name>.json.
func New(name string) (*Store, error) {
	dir, err := DefaultDir()
	if err != nil {
		return nil, err
	}
	return NewAt(dir, name)
}

// NewAt returns a Store at dir/<name>.json. dir must be an absolute path.
func NewAt(dir, name string) (*Store, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, errors.New("tokenstore: directory must be an absolute path")
	}
	return &Store{
		dir:  filepath.Clean(dir),
		name: name,
		now:  func() time.Time { return time.Now().UTC() },
	}, nil
}

// Path returns the path to the token record JSON file.
func (s *Store) Path() string {
	return filepath.Join(s.dir, s.name+".json")
}

// LockPath returns the path to the inter-process lock file.
func (s *Store) LockPath() string {
	return filepath.Join(s.dir, s.name+".lock")
}

// Load acquires the store lock, verifies directory and file safety, reads at
// most MaxRecordBytes, and returns the decoded Record. It returns ErrNotFound
// without creating the state directory if no record exists yet.
func (s *Store) Load(ctx context.Context) (Record, error) {
	if err := s.checkDir(); err != nil {
		return Record{}, err
	}
	unlock, err := acquireLock(ctx, s.LockPath())
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = unlock() }()

	return s.loadLocked(ctx)
}

// Save acquires the store lock, validates rec, ensures directory safety, and
// atomically writes rec with mode 0600.
func (s *Store) Save(ctx context.Context, rec Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	normalized, err := normalizeRecord(rec, Record{}, s.now())
	if err != nil {
		return err
	}
	if err := s.ensureDir(); err != nil {
		return err
	}
	unlock, err := acquireLock(ctx, s.LockPath())
	if err != nil {
		return err
	}
	defer func() { _ = unlock() }()

	return s.saveLocked(ctx, normalized)
}

// Update holds the exclusive inter-process lock across loading the existing
// record, running fn, and atomically saving the updated record. It returns
// ErrNotFound if no record exists yet.
func (s *Store) Update(ctx context.Context, fn func(ctx context.Context, current Record) (Record, error)) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if err := s.checkDir(); err != nil {
		return Record{}, err
	}
	unlock, err := acquireLock(ctx, s.LockPath())
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = unlock() }()

	current, err := s.loadLocked(ctx)
	if err != nil {
		return Record{}, err
	}
	next, err := fn(ctx, current)
	if err != nil {
		return Record{}, err
	}
	normalized, err := normalizeRecord(next, current, s.now())
	if err != nil {
		return Record{}, err
	}
	// Always persist a rotated token returned by fn, even if ctx was cancelled.
	if err := s.saveLocked(context.Background(), normalized); err != nil {
		return Record{}, err
	}
	return normalized, nil
}

func normalizeRecord(rec, previous Record, now time.Time) (Record, error) {
	if err := rec.Validate(); err != nil {
		return Record{}, err
	}
	origin, err := NormalizeOrigin(rec.APIOrigin)
	if err != nil {
		return Record{}, fmt.Errorf("tokenstore: invalid API origin: %w", err)
	}
	tokenURL, err := NormalizeTokenURL(rec.TokenURL)
	if err != nil {
		return Record{}, fmt.Errorf("tokenstore: invalid token URL: %w", err)
	}
	rec.APIOrigin = origin
	rec.TokenURL = tokenURL
	if rec.CreatedAt.IsZero() {
		if !previous.CreatedAt.IsZero() {
			rec.CreatedAt = previous.CreatedAt
		} else {
			rec.CreatedAt = now
		}
	}
	if rec.UpdatedAt.IsZero() || (!previous.UpdatedAt.IsZero() && rec.UpdatedAt.Equal(previous.UpdatedAt)) {
		rec.UpdatedAt = now
	}
	return rec, nil
}

func (s *Store) checkDir() error {
	info, err := os.Lstat(s.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return fmt.Errorf("tokenstore: stat state directory: %w", err)
	}
	return checkDirInfo(info)
}

func (s *Store) ensureDir() error {
	info, err := os.Lstat(s.dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("tokenstore: stat state directory: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(s.dir), dirMode); err != nil {
			return fmt.Errorf("tokenstore: create state directory parent: %w", err)
		}
		if err := os.Mkdir(s.dir, dirMode); err != nil {
			if !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("tokenstore: create state directory: %w", err)
			}
		} else if err := os.Chmod(s.dir, dirMode); err != nil {
			return fmt.Errorf("tokenstore: set state directory permissions: %w", err)
		}
		info, err = os.Lstat(s.dir)
		if err != nil {
			return fmt.Errorf("tokenstore: stat created state directory: %w", err)
		}
	}
	return checkDirInfo(info)
}

func checkDirInfo(info fs.FileInfo) error {
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: state directory is a symlink", ErrUnsafeFile)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: state directory is not a directory", ErrUnsafeFile)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: state directory mode %04o is too permissive (want 0700)", ErrUnsafeFile, info.Mode().Perm())
	}
	return nil
}

func (s *Store) loadLocked(ctx context.Context) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	path := s.Path()
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
			return Record{}, ErrNotFound
		}
		if errors.Is(err, syscall.ELOOP) {
			return Record{}, fmt.Errorf("%w: token file is a symlink", ErrUnsafeFile)
		}
		return Record{}, fmt.Errorf("tokenstore: open token file: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return Record{}, fmt.Errorf("tokenstore: stat token file: %w", err)
	}
	if err := checkRegularFileMode(info, "token file"); err != nil {
		return Record{}, err
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxRecordBytes+1))
	if err != nil {
		return Record{}, fmt.Errorf("tokenstore: read token file: %w", err)
	}
	if len(data) > MaxRecordBytes {
		return Record{}, ErrTooLarge
	}

	var rec Record
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		// Never wrap decoding errors or echo file contents, which may hold a token.
		return Record{}, errors.New("tokenstore: invalid token record JSON")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Record{}, errors.New("tokenstore: unexpected trailing data in token record")
	}
	if err := rec.Validate(); err != nil {
		return Record{}, err
	}
	return rec, nil
}

func (s *Store) saveLocked(ctx context.Context, rec Record) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if info, lerr := os.Lstat(s.Path()); lerr == nil {
		if err := checkRegularFileMode(info, "token file"); err != nil {
			return err
		}
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return fmt.Errorf("tokenstore: stat token file: %w", lerr)
	}

	payload, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return errors.New("tokenstore: encode token record")
	}
	payload = append(payload, '\n')
	if len(payload) > MaxRecordBytes {
		return ErrTooLarge
	}

	tmp, err := os.CreateTemp(s.dir, "."+s.name+".tmp-*")
	if err != nil {
		return fmt.Errorf("tokenstore: create temporary file: %w", err)
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = tmp.Close()
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()

	if err := tmp.Chmod(fileMode); err != nil {
		return fmt.Errorf("tokenstore: set temporary file permissions: %w", err)
	}
	if _, err := tmp.Write(payload); err != nil {
		return fmt.Errorf("tokenstore: write temporary file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("tokenstore: sync temporary file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("tokenstore: close temporary file: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.Path()); err != nil {
		return fmt.Errorf("tokenstore: replace token file: %w", err)
	}
	renamed = true
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("tokenstore: sync state directory: %w", err)
	}
	return nil
}

func checkRegularFileMode(info fs.FileInfo, label string) error {
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symlink", ErrUnsafeFile, label)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file (%s)", ErrUnsafeFile, label, info.Mode().Type())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s mode %04o is too permissive (want 0600)", ErrUnsafeFile, label, info.Mode().Perm())
	}
	return nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	return errors.Join(syncErr, closeErr)
}
