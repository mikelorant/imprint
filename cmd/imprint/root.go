package main

import (
	"io"
	"log/slog"

	"github.com/spf13/cobra"
)

type cliEnv struct {
	stdin   io.Reader
	stdout  io.Writer
	stderr  io.Writer
	verbose bool
	logger  *slog.Logger
}

func newLogger(stderr io.Writer, verbose bool) *slog.Logger {
	level := slog.LevelWarn
	if verbose {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
}

func newRootCmd(stdin io.Reader, stdout, stderr io.Writer) *cobra.Command {
	env := &cliEnv{
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
		logger: newLogger(stderr, false),
	}

	root := &cobra.Command{
		Use:           "imprint",
		Short:         "Compile content packages into display-ready images",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			env.logger = newLogger(env.stderr, env.verbose)
		},
	}
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.PersistentFlags().BoolVarP(&env.verbose, "verbose", "v", false, "enable debug logging on stderr")
	root.AddCommand(
		newValidateCmd(env),
		newFetchCmd(env),
		newTransformCmd(env),
		newComposeCmd(env),
		newRenderCmd(env),
		newPreviewCmd(env),
		newRunCmd(env),
		newAuthCmd(env),
	)

	return root
}
