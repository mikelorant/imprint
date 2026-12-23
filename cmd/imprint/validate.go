package main

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/mikelorant/imprint/internal/compose"
	"github.com/mikelorant/imprint/internal/config"
	"github.com/mikelorant/imprint/internal/source"
	"github.com/mikelorant/imprint/internal/transform"
)

const maxTransformBytes = 1 << 20

func newValidateCmd(env *cliEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "validate <pkg>",
		Short: "Validate a content package without running sources or expanding secrets",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return validatePackage(cmd.Context(), env, args[0])
		},
	}
}

// validatePackage checks pipeline.yaml and the package-local files it names
// without expanding environment variables, running commands, or touching the
// network.
func validatePackage(ctx context.Context, env *cliEnv, pkgDir string) error {
	env.logger.Debug("validating package", "package", pkgDir)

	cfg, err := config.Load(pkgDir)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	if err := validateSourceFile(ctx, pkgDir, cfg.Source); err != nil {
		return fmt.Errorf("source: %w", err)
	}

	if err := validateTransform(ctx, pkgDir, cfg.Transform); err != nil {
		return fmt.Errorf("transform: %w", err)
	}

	if _, err := compose.NewHTMLTemplate(
		pkgDir,
		cfg.Render.Template,
		cfg.Render.JavaScriptEnabled(),
		cfg.Render.Timeout.Duration,
		nil,
	); err != nil {
		return fmt.Errorf("compose: %w", err)
	}

	if _, err := cfg.Encode.GreyPalette(); err != nil {
		return fmt.Errorf("encode: %w", err)
	}

	env.logger.Debug("package is valid", "name", cfg.Name, "package", pkgDir)
	return nil
}

func validateSourceFile(ctx context.Context, pkgDir string, src config.SourceConfig) error {
	if src.Type != "file" {
		return nil
	}
	noEnv := func(string) (string, bool) { return "", false }
	literal, err := config.ExpandEnv(src.Path, noEnv)
	if err != nil {
		// Paths referencing ${VAR} are deferred until the acquire stage runs.
		return nil
	}
	var maxBytes int64
	if src.MaxBytes != nil {
		maxBytes = *src.MaxBytes
	}
	if _, err := (source.File{
		Root:     pkgDir,
		Path:     literal,
		MaxBytes: maxBytes,
	}).Fetch(ctx); err != nil {
		return err
	}
	return nil
}

func validateTransform(ctx context.Context, pkgDir string, tf config.TransformConfig) error {
	if tf.Type != "jq" {
		return nil
	}
	program := tf.Expr
	if tf.File != "" {
		data, err := (source.File{
			Root:     pkgDir,
			Path:     tf.File,
			MaxBytes: maxTransformBytes,
		}).Fetch(ctx)
		if err != nil {
			return err
		}
		program = string(data)
	}
	if _, err := transform.NewJQ(program); err != nil {
		return err
	}
	return nil
}
