package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"image/color"
	"io/fs"
	"strings"
)

// version is the only pipeline.yaml schema version.
const version = 1

// validate checks a Config that has had its defaults applied. It reads no
// files and expands no variables.
func (c Config) validate() error {
	if c.Version != version {
		return fmt.Errorf("version: must be %d, got %d", version, c.Version)
	}
	if c.Name == "" {
		return errors.New("name: required")
	}
	if err := c.Source.validate(); err != nil {
		return fmt.Errorf("source.%w", err)
	}
	if err := c.Transform.validate(); err != nil {
		return fmt.Errorf("transform.%w", err)
	}
	if err := c.Render.validate(); err != nil {
		return fmt.Errorf("render.%w", err)
	}
	if err := c.Encode.validate(); err != nil {
		return fmt.Errorf("encode.%w", err)
	}
	if c.Destination != nil {
		if err := c.Destination.validate(); err != nil {
			return fmt.Errorf("destination.%w", err)
		}
	}
	return nil
}

func (s SourceConfig) validate() error {
	hasPath, hasCommand, hasArgs := s.Path != "", s.Command != "", s.Args != nil
	switch s.Type {
	case "file":
		if hasCommand || hasArgs {
			return errors.New("type: file takes no command or args")
		}
		if !hasPath {
			return errors.New("path: required for type file")
		}
		// A path with a variable is only known once expanded; the file source
		// confines it then. One that expands without any, such as "$${x}", is
		// checked now.
		noVariables := func(string) (string, bool) { return "", false }
		if literal, err := ExpandEnv(s.Path, noVariables); err == nil {
			if err := validatePackagePath(literal); err != nil {
				return fmt.Errorf("path: %w", err)
			}
		}
	case "stdin":
		if hasPath || hasCommand || hasArgs {
			return errors.New("type: stdin takes no path, command or args")
		}
	case "exec":
		if hasPath {
			return errors.New("type: exec takes no path")
		}
		if !hasCommand {
			return errors.New("command: required for type exec")
		}
	default:
		return fmt.Errorf("type: must be file, stdin or exec, got %q", s.Type)
	}
	if err := validateTimeout(s.Timeout); err != nil {
		return err
	}
	if s.MaxBytes != nil && *s.MaxBytes <= 0 {
		return fmt.Errorf("max_bytes: must be positive, got %d", *s.MaxBytes)
	}
	return nil
}

func (t TransformConfig) validate() error {
	hasFile, hasExpr := t.File != "", t.Expr != ""
	switch t.Type {
	case "identity":
		if hasFile || hasExpr {
			return errors.New("type: identity takes no file or expr")
		}
	case "jq":
		if hasFile == hasExpr {
			return errors.New("type: jq needs exactly one of file or expr")
		}
		if hasFile {
			if err := validatePackagePath(t.File); err != nil {
				return fmt.Errorf("file: %w", err)
			}
		}
	default:
		return fmt.Errorf("type: must be identity or jq, got %q", t.Type)
	}
	return validateTimeout(t.Timeout)
}

func (r RenderConfig) validate() error {
	if r.Type != "html" {
		return fmt.Errorf("type: must be html, got %q", r.Type)
	}
	if r.Backend != "webengine" {
		return fmt.Errorf("backend: must be webengine, got %q", r.Backend)
	}
	if err := validatePackagePath(r.Template); err != nil {
		return fmt.Errorf("template: %w", err)
	}
	if r.Width <= 0 {
		return fmt.Errorf("width: must be positive, got %d", r.Width)
	}
	if r.Height <= 0 {
		return fmt.Errorf("height: must be positive, got %d", r.Height)
	}
	return validateTimeout(r.Timeout)
}

func (e EncodeConfig) validate() error {
	if e.Format != "png" {
		return fmt.Errorf("format: must be png, got %q", e.Format)
	}
	if e.BitDepth != nil && *e.BitDepth != defaultBitDepth {
		return fmt.Errorf("bit_depth: must be %d, got %d", defaultBitDepth, *e.BitDepth)
	}
	if _, err := e.GreyPalette(); err != nil {
		return fmt.Errorf("palette: %w", err)
	}
	if e.Dithering != defaultDithering {
		return fmt.Errorf("dithering: must be %s, got %q", defaultDithering, e.Dithering)
	}
	if e.Overflow != defaultOverflow {
		return fmt.Errorf("overflow: must be %s, got %q", defaultOverflow, e.Overflow)
	}
	return nil
}

// GreyPalette returns the four palette entries in their configured order. They
// must be different grey #RRGGBB shades.
func (e EncodeConfig) GreyPalette() ([4]color.Gray, error) {
	var palette [4]color.Gray
	if len(e.Palette) != len(palette) {
		return [4]color.Gray{}, fmt.Errorf("needs %d shades, got %d", len(palette), len(e.Palette))
	}
	seen := make(map[uint8]bool, len(palette))
	for i, entry := range e.Palette {
		digits, hasHash := strings.CutPrefix(entry, "#")
		rgb, err := hex.DecodeString(digits)
		if !hasHash || err != nil || len(rgb) != 3 {
			return [4]color.Gray{}, fmt.Errorf("%q is not a #RRGGBB colour", entry)
		}
		if rgb[0] != rgb[1] || rgb[1] != rgb[2] {
			return [4]color.Gray{}, fmt.Errorf("%q is not grey", entry)
		}
		if seen[rgb[0]] {
			return [4]color.Gray{}, fmt.Errorf("%q repeats a shade", entry)
		}
		seen[rgb[0]] = true
		palette[i] = color.Gray{Y: rgb[0]}
	}
	return palette, nil
}

func (d DestinationConfig) validate() error {
	switch d.Type {
	case "file":
		if d.Path == "" {
			return errors.New("path: required for type file")
		}
	case "stdout":
		if d.Path != "" {
			return errors.New("type: stdout takes no path")
		}
	default:
		return fmt.Errorf("type: must be file or stdout, got %q", d.Type)
	}
	return nil
}

// validatePackagePath accepts a slash-separated path to a file that stays inside
// the package. Symlinks are confined by os.Root when the file is opened.
func validatePackagePath(path string) error {
	switch path {
	case "":
		return errors.New("required")
	case ".":
		return errors.New(`"." is the package directory, not a file`)
	}
	if !fs.ValidPath(path) || strings.Contains(path, `\`) {
		return fmt.Errorf("%q is not a relative path inside the package", path)
	}
	return nil
}

func validateTimeout(timeout *Duration) error {
	if timeout != nil && timeout.Duration <= 0 {
		return fmt.Errorf("timeout: must be positive, got %s", timeout.Duration)
	}
	return nil
}
