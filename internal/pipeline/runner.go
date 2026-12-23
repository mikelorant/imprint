package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/mikelorant/imprint/internal/compose"
	"github.com/mikelorant/imprint/internal/config"
	"github.com/mikelorant/imprint/internal/destination"
	"github.com/mikelorant/imprint/internal/encode"
	"github.com/mikelorant/imprint/internal/transform"
)

// Encoder turns a rendered image into an encoded artifact.
type Encoder interface {
	Encode(context.Context, image.Image) (encode.Artifact, error)
}

// Destination delivers a completed artifact.
type Destination interface {
	Deliver(context.Context, encode.Artifact) error
}

// Options configures a pipeline invocation.
type Options struct {
	PackageDir  string
	FixturePath string                      // non-empty overrides configured source (preview)
	GeneratedAt *time.Time                  // nil captures time.Now() once per call
	DebugDir    string                      // opt-in; writes 01..05 stage files (mode 0600)
	Logger      *slog.Logger                // nil discards
	Stdin       io.Reader                   // nil -> os.Stdin
	Stdout      io.Writer                   // nil -> os.Stdout
	EnvLookup   func(string) (string, bool) // nil -> os.LookupEnv
}

// Validate loads pipeline.yaml, compiles the transform, parses the HTML
// template and checks the palette. It never expands environment variables or
// runs any source.
func Validate(ctx context.Context, packageDir string) error {
	if err := ctx.Err(); err != nil {
		return stageErr(StageConfig, err)
	}
	cfg, err := loadConfig(packageDir)
	if err != nil {
		return err
	}
	if _, err := buildTransform(packageDir, cfg.Transform); err != nil {
		return err
	}
	if _, err := buildComposer(packageDir, cfg.Render); err != nil {
		return err
	}
	if _, err := buildEncoder(cfg.Render, cfg.Encode); err != nil {
		return err
	}
	return nil
}

// Fetch executes only the Acquire stage and returns raw source bytes.
func Fetch(ctx context.Context, opts Options) ([]byte, error) {
	cfg, err := loadConfig(opts.PackageDir)
	if err != nil {
		return nil, err
	}
	return fetch(ctx, opts, cfg)
}

// Transform runs Acquire, decoding (strict single-document JSON, or raw UTF-8
// text when transform.type is "text") and Transform.
func Transform(ctx context.Context, opts Options) (any, error) {
	cfg, err := loadConfig(opts.PackageDir)
	if err != nil {
		return nil, err
	}
	raw, err := fetch(ctx, opts, cfg)
	if err != nil {
		return nil, err
	}
	return runTransform(ctx, opts, cfg, raw)
}

// Compose runs Acquire, Transform and Compose.
func Compose(ctx context.Context, opts Options) (compose.Document, error) {
	cfg, err := loadConfig(opts.PackageDir)
	if err != nil {
		return compose.Document{}, err
	}
	loc, err := ResolveLocation(envLookup(opts))
	if err != nil {
		return compose.Document{}, stageErr(StageCompose, err)
	}
	raw, err := fetch(ctx, opts, cfg)
	if err != nil {
		return compose.Document{}, err
	}
	data, err := runTransform(ctx, opts, cfg, raw)
	if err != nil {
		return compose.Document{}, err
	}
	return runCompose(ctx, opts, cfg, data, loc)
}

// Render runs Acquire, Transform, Compose, Render and Encode. It ignores
// destination and never expands destination variables.
func Render(ctx context.Context, opts Options) (encode.Artifact, error) {
	cfg, err := loadConfig(opts.PackageDir)
	if err != nil {
		return encode.Artifact{}, err
	}
	return renderWithConfig(ctx, opts, cfg)
}

// Run executes all pipeline stages. When dryRun is true it never requires or
// expands the configured destination, and only writes to outPath if provided.
// When dryRun is false it validates and expands the destination before Acquire,
// rejects outPath, and delivers only after all earlier stages succeed.
func Run(ctx context.Context, opts Options, dryRun bool, outPath string) error {
	cfg, err := loadConfig(opts.PackageDir)
	if err != nil {
		return err
	}
	var dest Destination
	if dryRun {
		if outPath != "" {
			dest = destination.File{Path: outPath}
		}
	} else {
		if outPath != "" {
			return stageErr(StageDeliver, errors.New("output path is only valid with --dry-run"))
		}
		dest, err = buildDestination(opts, cfg.Destination, envLookup(opts))
		if err != nil {
			return err
		}
	}
	artifact, err := renderWithConfig(ctx, opts, cfg)
	if err != nil {
		return err
	}
	if dest == nil {
		return nil
	}
	logStage(opts.Logger, ctx, StageDeliver, "start", "bytes", len(artifact.Bytes))
	if err := dest.Deliver(ctx, artifact); err != nil {
		return stageErr(StageDeliver, err)
	}
	logStage(opts.Logger, ctx, StageDeliver, "done")
	return nil
}

func renderWithConfig(ctx context.Context, opts Options, cfg config.Config) (encode.Artifact, error) {
	loc, err := ResolveLocation(envLookup(opts))
	if err != nil {
		return encode.Artifact{}, stageErr(StageCompose, err)
	}
	raw, err := fetch(ctx, opts, cfg)
	if err != nil {
		return encode.Artifact{}, err
	}
	data, err := runTransform(ctx, opts, cfg, raw)
	if err != nil {
		return encode.Artifact{}, err
	}
	doc, err := runCompose(ctx, opts, cfg, data, loc)
	if err != nil {
		return encode.Artifact{}, err
	}
	img, err := runRender(ctx, opts, doc)
	if err != nil {
		return encode.Artifact{}, err
	}
	return runEncode(ctx, opts, cfg, img)
}

func fetch(ctx context.Context, opts Options, cfg config.Config) ([]byte, error) {
	src, err := buildSource(ctx, opts, cfg.Source, envLookup(opts))
	if err != nil {
		return nil, err
	}
	logStage(opts.Logger, ctx, StageAcquire, "start")
	fetchCtx, cancel := context.WithTimeout(ctx, cfg.Source.Timeout.Duration)
	defer cancel()
	raw, err := src.Fetch(fetchCtx)
	if err != nil {
		return nil, stageErr(StageAcquire, err)
	}
	if err := writeDebug(opts.DebugDir, "01-raw.json", raw); err != nil {
		return nil, stageErr(StageAcquire, err)
	}
	logStage(opts.Logger, ctx, StageAcquire, "done", "bytes", len(raw))
	return raw, nil
}

func runTransform(ctx context.Context, opts Options, cfg config.Config, raw []byte) (any, error) {
	tr, err := buildTransform(opts.PackageDir, cfg.Transform)
	if err != nil {
		return nil, err
	}
	logStage(opts.Logger, ctx, StageTransform, "start")
	var decoded any
	if cfg.Transform.Type == "text" {
		if !utf8.Valid(raw) {
			return nil, stageErr(StageTransform, errors.New("input is not valid UTF-8"))
		}
		decoded = string(raw)
	} else {
		decoded, err = transform.DecodeJSON(raw)
		if err != nil {
			return nil, stageErr(StageTransform, err)
		}
	}
	trCtx, cancel := context.WithTimeout(ctx, cfg.Transform.Timeout.Duration)
	defer cancel()
	data, err := tr.Transform(trCtx, decoded)
	if err != nil {
		return nil, stageErr(StageTransform, err)
	}
	if opts.DebugDir != "" {
		encoded, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			return nil, stageErr(StageTransform, fmt.Errorf("debug output: %w", err))
		}
		if err := writeDebug(opts.DebugDir, "02-transformed.json", append(encoded, '\n')); err != nil {
			return nil, stageErr(StageTransform, err)
		}
	}
	logStage(opts.Logger, ctx, StageTransform, "done")
	return data, nil
}

func runCompose(ctx context.Context, opts Options, cfg config.Config, data any, loc *time.Location) (compose.Document, error) {
	composer, err := buildComposer(opts.PackageDir, cfg.Render)
	if err != nil {
		return compose.Document{}, err
	}
	gen := time.Now()
	if opts.GeneratedAt != nil {
		gen = *opts.GeneratedAt
	}
	rctx := compose.RenderContext{
		GeneratedAt: gen.Unix(),
		Timezone:    loc.String(),
		Width:       cfg.Render.Width,
		Height:      cfg.Render.Height,
	}
	logStage(opts.Logger, ctx, StageCompose, "start")
	doc, err := composer.Compose(ctx, data, rctx)
	if err != nil {
		return compose.Document{}, stageErr(StageCompose, err)
	}
	if err := writeDebug(opts.DebugDir, "03-composed.html", doc.HTML); err != nil {
		return compose.Document{}, stageErr(StageCompose, err)
	}
	logStage(opts.Logger, ctx, StageCompose, "done", "bytes", len(doc.HTML))
	return doc, nil
}

func runRender(ctx context.Context, opts Options, doc compose.Document) (image.Image, error) {
	renderer := buildRenderer(opts)
	logStage(opts.Logger, ctx, StageRender, "start", "width", doc.Width, "height", doc.Height)
	img, err := renderer.Render(ctx, doc)
	if err != nil {
		return nil, stageErr(StageRender, err)
	}
	if opts.DebugDir != "" {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, stageErr(StageRender, fmt.Errorf("debug output: %w", err))
		}
		if err := writeDebug(opts.DebugDir, "04-rendered.png", buf.Bytes()); err != nil {
			return nil, stageErr(StageRender, err)
		}
	}
	logStage(opts.Logger, ctx, StageRender, "done")
	return img, nil
}

func runEncode(ctx context.Context, opts Options, cfg config.Config, img image.Image) (encode.Artifact, error) {
	enc, err := buildEncoder(cfg.Render, cfg.Encode)
	if err != nil {
		return encode.Artifact{}, err
	}
	logStage(opts.Logger, ctx, StageEncode, "start")
	artifact, err := enc.Encode(ctx, img)
	if err != nil {
		return encode.Artifact{}, stageErr(StageEncode, err)
	}
	if err := writeDebug(opts.DebugDir, "05-encoded.png", artifact.Bytes); err != nil {
		return encode.Artifact{}, stageErr(StageEncode, err)
	}
	logStage(opts.Logger, ctx, StageEncode, "done", "bytes", len(artifact.Bytes))
	return artifact, nil
}

func ensureDebugDir(dir string) error {
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("debug dir: symlink not allowed: %s", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("debug dir: not a directory: %s", dir)
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("debug dir: permissions %04o are too permissive (want 0700 or stricter): %s", info.Mode().Perm(), dir)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("debug dir: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("debug dir: %w", err)
	}
	return nil
}

func writeDebug(dir, name string, data []byte) (err error) {
	if dir == "" {
		return nil
	}
	if err := ensureDebugDir(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return fmt.Errorf("debug file %s: %w", name, err)
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = tmp.Close()
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("debug file %s: %w", name, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("debug file %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("debug file %s: %w", name, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("debug file %s: %w", name, err)
	}
	renamed = true
	return nil
}

func logStage(logger *slog.Logger, ctx context.Context, stage, event string, args ...any) {
	if logger == nil {
		return
	}
	logger.Log(ctx, slog.LevelDebug, "pipeline stage", append([]any{"stage", stage, "event", event}, args...)...)
}
