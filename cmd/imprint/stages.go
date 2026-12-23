package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/mikelorant/imprint/internal/destination"
	"github.com/mikelorant/imprint/internal/encode"
	"github.com/mikelorant/imprint/internal/pipeline"
)

type stageFlags struct {
	generatedAt string
	debugDir    string
	outPath     string
	fixture     string
	dryRun      bool
}

func (f *stageFlags) addCommon(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.generatedAt, "generated-at", "", "override generation timestamp (RFC3339)")
	cmd.Flags().StringVar(&f.debugDir, "debug-dir", "", "write intermediate stage artifacts to directory (mode 0600)")
}

func (f *stageFlags) options(env *cliEnv, pkgDir string) (pipeline.Options, error) {
	gen, err := parseGeneratedAt(f.generatedAt)
	if err != nil {
		return pipeline.Options{}, err
	}
	return pipeline.Options{
		PackageDir:  pkgDir,
		FixturePath: f.fixture,
		GeneratedAt: gen,
		DebugDir:    f.debugDir,
		Logger:      env.logger,
		Stdin:       env.stdin,
		Stdout:      env.stdout,
	}, nil
}

func parseGeneratedAt(raw string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, fmt.Errorf("invalid --generated-at %q: %w", raw, err)
	}
	return &t, nil
}

func deliverOutput(ctx context.Context, stdout io.Writer, outPath string, data []byte, mime string) error {
	artifact := encode.Artifact{Bytes: data, MIME: mime}
	if outPath == "" || outPath == "-" {
		return (destination.Stdout{Writer: stdout}).Deliver(ctx, artifact)
	}
	return (destination.File{Path: outPath}).Deliver(ctx, artifact)
}

func newFetchCmd(env *cliEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "fetch <pkg>",
		Short: "Run the acquire stage and write raw source bytes to stdout",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := pipeline.Options{
				PackageDir: args[0],
				Logger:     env.logger,
				Stdin:      env.stdin,
				Stdout:     env.stdout,
			}
			raw, err := pipeline.Fetch(cmd.Context(), opts)
			if err != nil {
				return err
			}
			return (destination.Stdout{Writer: env.stdout}).Deliver(cmd.Context(), encode.Artifact{Bytes: raw})
		},
	}
}

func newTransformCmd(env *cliEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "transform <pkg>",
		Short: "Run acquire and transform stages and write JSON to stdout",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := pipeline.Options{
				PackageDir: args[0],
				Logger:     env.logger,
				Stdin:      env.stdin,
				Stdout:     env.stdout,
			}
			data, err := pipeline.Transform(cmd.Context(), opts)
			if err != nil {
				return err
			}
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(data); err != nil {
				return fmt.Errorf("transform: encode output: %w", err)
			}
			return (destination.Stdout{Writer: env.stdout}).Deliver(cmd.Context(), encode.Artifact{Bytes: buf.Bytes(), MIME: "application/json"})
		},
	}
}

func newComposeCmd(env *cliEnv) *cobra.Command {
	var sf stageFlags
	cmd := &cobra.Command{
		Use:   "compose <pkg>",
		Short: "Run acquire, transform and compose stages and write HTML",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts, err := sf.options(env, args[0])
			if err != nil {
				return err
			}
			doc, err := pipeline.Compose(cmd.Context(), opts)
			if err != nil {
				return err
			}
			return deliverOutput(cmd.Context(), env.stdout, sf.outPath, doc.HTML, "text/html; charset=utf-8")
		},
	}
	cmd.Flags().StringVarP(&sf.outPath, "out", "o", "", "output file path (default or - writes stdout)")
	sf.addCommon(cmd)
	return cmd
}

func newRenderCmd(env *cliEnv) *cobra.Command {
	var sf stageFlags
	cmd := &cobra.Command{
		Use:   "render <pkg>",
		Short: "Run through encode without delivering and write the PNG",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if sf.outPath == "" {
				return errors.New("required flag -o/--out not set")
			}
			opts, err := sf.options(env, args[0])
			if err != nil {
				return err
			}
			artifact, err := pipeline.Render(cmd.Context(), opts)
			if err != nil {
				return err
			}
			return deliverOutput(cmd.Context(), env.stdout, sf.outPath, artifact.Bytes, artifact.MIME)
		},
	}
	cmd.Flags().StringVarP(&sf.outPath, "out", "o", "", "output file path (- writes stdout)")
	sf.addCommon(cmd)
	return cmd
}

func newPreviewCmd(env *cliEnv) *cobra.Command {
	var sf stageFlags
	cmd := &cobra.Command{
		Use:   "preview <pkg>",
		Short: "Render a content package using a fixture file instead of its configured source",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if sf.fixture == "" {
				return errors.New("required flag --fixture not set")
			}
			if sf.outPath == "" {
				return errors.New("required flag -o/--out not set")
			}
			opts, err := sf.options(env, args[0])
			if err != nil {
				return err
			}
			artifact, err := pipeline.Render(cmd.Context(), opts)
			if err != nil {
				return err
			}
			return deliverOutput(cmd.Context(), env.stdout, sf.outPath, artifact.Bytes, artifact.MIME)
		},
	}
	cmd.Flags().StringVar(&sf.fixture, "fixture", "", "path to fixture JSON file (overrides configured source)")
	cmd.Flags().StringVarP(&sf.outPath, "out", "o", "", "output file path (- writes stdout)")
	sf.addCommon(cmd)
	return cmd
}

func newRunCmd(env *cliEnv) *cobra.Command {
	var sf stageFlags
	cmd := &cobra.Command{
		Use:   "run <pkg>",
		Short: "Run all pipeline stages and deliver to the configured destination",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !sf.dryRun && sf.fixture != "" {
				return errors.New("--fixture is only valid with --dry-run")
			}
			if !sf.dryRun && sf.outPath != "" {
				return errors.New("output path is only valid with --dry-run")
			}
			opts, err := sf.options(env, args[0])
			if err != nil {
				return err
			}
			if sf.dryRun && sf.outPath == "-" {
				artifact, err := pipeline.Render(cmd.Context(), opts)
				if err != nil {
					return err
				}
				return (destination.Stdout{Writer: env.stdout}).Deliver(cmd.Context(), artifact)
			}
			return pipeline.Run(cmd.Context(), opts, sf.dryRun, sf.outPath)
		},
	}
	cmd.Flags().BoolVar(&sf.dryRun, "dry-run", false, "run without delivering to the configured destination")
	cmd.Flags().StringVar(&sf.fixture, "fixture", "", "path to fixture JSON file (only valid with --dry-run)")
	cmd.Flags().StringVarP(&sf.outPath, "out", "o", "", "output file path (only valid with --dry-run; - writes stdout)")
	sf.addCommon(cmd)
	return cmd
}
