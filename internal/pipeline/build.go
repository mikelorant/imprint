package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mikelorant/imprint/internal/compose"
	"github.com/mikelorant/imprint/internal/config"
	"github.com/mikelorant/imprint/internal/destination"
	"github.com/mikelorant/imprint/internal/encode"
	"github.com/mikelorant/imprint/internal/render"
	"github.com/mikelorant/imprint/internal/source"
	"github.com/mikelorant/imprint/internal/transform"
)

// maxJQFileBytes caps a package-local jq program file.
const maxJQFileBytes = 1 << 20

func loadConfig(packageDir string) (config.Config, error) {
	cfg, err := config.Load(packageDir)
	if err != nil {
		return config.Config{}, stageErr(StageConfig, err)
	}
	return cfg, nil
}

func envLookup(opts Options) func(string) (string, bool) {
	if opts.EnvLookup != nil {
		return opts.EnvLookup
	}
	return os.LookupEnv
}

func sourceMaxBytes(cfg config.SourceConfig) int64 {
	if cfg.MaxBytes != nil {
		return *cfg.MaxBytes
	}
	return 0
}

// buildSource constructs the Acquire stage. When opts.FixturePath is set it
// returns a file source for the fixture without touching or expanding cfg.
func buildSource(ctx context.Context, opts Options, cfg config.SourceConfig, lookup func(string) (string, bool)) (source.Source, error) {
	if opts.FixturePath != "" {
		return buildFixtureSource(opts.PackageDir, opts.FixturePath)
	}
	maxBytes := sourceMaxBytes(cfg)
	switch cfg.Type {
	case "file":
		path, err := config.ExpandEnv(cfg.Path, lookup)
		if err != nil {
			return nil, stageErr(StageAcquire, fmt.Errorf("source.path: %w", err))
		}
		return source.File{Root: opts.PackageDir, Path: path, MaxBytes: maxBytes}, nil
	case "stdin":
		return source.Stdin{Reader: opts.Stdin, MaxBytes: maxBytes}, nil
	case "exec":
		command, err := config.ExpandEnv(cfg.Command, lookup)
		if err != nil {
			return nil, stageErr(StageAcquire, fmt.Errorf("source.command: %w", err))
		}
		args := make([]string, len(cfg.Args))
		for i, raw := range cfg.Args {
			expanded, err := config.ExpandEnv(raw, lookup)
			if err != nil {
				return nil, stageErr(StageAcquire, fmt.Errorf("source.args[%d]: %w", i, err))
			}
			args[i] = expanded
		}
		return source.Exec{Root: opts.PackageDir, Command: command, Args: args, MaxBytes: maxBytes}, nil
	case "http":
		return buildHTTPSource(ctx, opts, cfg, lookup)
	default:
		return nil, stageErr(StageAcquire, fmt.Errorf("unsupported source type %q", cfg.Type))
	}
}

func buildFixtureSource(packageDir, fixturePath string) (source.Source, error) {
	if filepath.IsAbs(fixturePath) {
		abs := filepath.Clean(fixturePath)
		return source.File{Root: filepath.Dir(abs), Path: filepath.Base(abs)}, nil
	}
	absPkg, err := filepath.Abs(packageDir)
	if err != nil {
		return nil, stageErr(StageAcquire, fmt.Errorf("fixture %q: %w", fixturePath, err))
	}
	candidate := filepath.Join(absPkg, fixturePath)
	if _, err := os.Lstat(candidate); err == nil {
		rel, relErr := filepath.Rel(absPkg, candidate)
		if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return source.File{Root: packageDir, Path: filepath.ToSlash(rel)}, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, stageErr(StageAcquire, fmt.Errorf("fixture %q: %w", fixturePath, err))
	}
	abs, err := filepath.Abs(fixturePath)
	if err != nil {
		return nil, stageErr(StageAcquire, fmt.Errorf("fixture %q: %w", fixturePath, err))
	}
	return source.File{Root: filepath.Dir(abs), Path: filepath.Base(abs)}, nil
}

func buildTransform(packageDir string, cfg config.TransformConfig) (transform.Transformer, error) {
	switch cfg.Type {
	case "", "identity", "text":
		return transform.Identity{}, nil
	case "jq":
		program := cfg.Expr
		if cfg.File != "" {
			data, err := readPackageFile(packageDir, cfg.File, maxJQFileBytes)
			if err != nil {
				return nil, stageErr(StageTransform, fmt.Errorf("transform file %q: %w", cfg.File, err))
			}
			program = string(data)
		}
		jq, err := transform.NewJQ(program)
		if err != nil {
			return nil, stageErr(StageTransform, err)
		}
		return jq, nil
	default:
		return nil, stageErr(StageTransform, fmt.Errorf("unsupported transform type %q", cfg.Type))
	}
}

// buildComposer passes nil for Location so go-webengine keeps the process's
// time.Local instead of mutating it across goroutines.
func buildComposer(packageDir string, cfg config.RenderConfig) (compose.Composer, error) {
	tmpl, err := compose.NewHTMLTemplate(
		packageDir,
		cfg.Template,
		cfg.JavaScriptEnabled(),
		cfg.Timeout.Duration,
		nil,
	)
	if err != nil {
		return nil, stageErr(StageCompose, err)
	}
	return tmpl, nil
}

func buildRenderer(opts Options) render.Renderer {
	return &render.WebEngine{Logger: opts.Logger}
}

func buildEncoder(cfg config.RenderConfig, enc config.EncodeConfig) (Encoder, error) {
	palette, err := enc.GreyPalette()
	if err != nil {
		return nil, stageErr(StageEncode, err)
	}
	return encode.PNG{
		Width:   cfg.Width,
		Height:  cfg.Height,
		Palette: palette,
	}, nil
}

// buildDestination constructs the Deliver stage and expands its variables.
// Destination URLs are secret and are never quoted in errors.
func buildDestination(opts Options, cfg *config.DestinationConfig, lookup func(string) (string, bool)) (Destination, error) {
	if cfg == nil {
		return nil, stageErr(StageDeliver, errors.New("destination is not configured"))
	}
	switch cfg.Type {
	case "file":
		path, err := config.ExpandEnv(cfg.Path, lookup)
		if err != nil {
			return nil, stageErr(StageDeliver, fmt.Errorf("destination.path: %w", err))
		}
		if !filepath.IsAbs(path) {
			resolved, err := resolvePackageDestPath(opts.PackageDir, path)
			if err != nil {
				return nil, stageErr(StageDeliver, fmt.Errorf("destination.path: %w", err))
			}
			path = resolved
		}
		return destination.File{Path: path}, nil
	case "stdout":
		return destination.Stdout{Writer: opts.Stdout}, nil
	case "http":
		target, err := cfg.ExpandURL(lookup)
		if err != nil {
			return nil, stageErr(StageDeliver, fmt.Errorf("destination.url: %w", err))
		}
		var timeout time.Duration
		if cfg.Timeout != nil {
			timeout = cfg.Timeout.Duration
		}
		return destination.HTTP{URL: target, Timeout: timeout}, nil
	default:
		return nil, stageErr(StageDeliver, errors.New("unsupported destination type"))
	}
}

// resolvePackageDestPath ensures a relative destination path stays inside
// packageDir, including after resolving symlinks on existing ancestors or the
// target itself.
func resolvePackageDestPath(packageDir, relPath string) (string, error) {
	switch relPath {
	case "":
		return "", errors.New("required")
	case ".":
		return "", errors.New(`"." is the package directory, not a file`)
	}
	if !fs.ValidPath(relPath) || strings.Contains(relPath, `\`) {
		return "", fmt.Errorf("%q is not a relative path inside the package", relPath)
	}
	absPkg, err := filepath.Abs(packageDir)
	if err != nil {
		return "", err
	}
	realPkg, err := filepath.EvalSymlinks(absPkg)
	if err != nil {
		return "", err
	}
	cur := filepath.Join(realPkg, filepath.FromSlash(relPath))
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			if !isWithinDir(realPkg, resolved) {
				return "", fmt.Errorf("%q resolves outside the package", relPath)
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			if !isWithinDir(realPkg, resolved) || resolved == realPkg {
				return "", fmt.Errorf("%q resolves outside the package", relPath)
			}
			return resolved, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if info, lerr := os.Lstat(cur); lerr == nil && info.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("%q traverses a dangling symlink", relPath)
		}
		if cur == realPkg {
			return "", fmt.Errorf("%q is outside the package", relPath)
		}
		tail = append(tail, filepath.Base(cur))
		cur = filepath.Dir(cur)
	}
}

func isWithinDir(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func readPackageFile(packageDir, path string, maxBytes int64) ([]byte, error) {
	root, err := os.OpenRoot(packageDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Without O_NONBLOCK, opening a FIFO blocks indefinitely.
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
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
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxBytes)
	}
	return data, nil
}
