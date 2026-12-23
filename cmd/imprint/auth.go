package main

import (
	"errors"
	"time"

	"github.com/spf13/cobra"

	"github.com/mikelorant/imprint/internal/pipeline"
)

func newAuthCmd(env *cliEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Manage authentication for content packages",
	}
	cmd.AddCommand(newAuthLoginCmd(env))
	return cmd
}

func newAuthLoginCmd(env *cliEnv) *cobra.Command {
	var (
		noBrowser bool
		manual    bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "login <pkg>",
		Short: "Authenticate a content package's OAuth 2.0 HTTP source",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if timeout < 0 {
				return errors.New("timeout must not be negative")
			}
			return pipeline.AuthLogin(cmd.Context(), pipeline.AuthLoginOptions{
				PackageDir: args[0],
				NoBrowser:  noBrowser,
				Manual:     manual,
				Timeout:    timeout,
				Input:      env.stdin,
				Output:     env.stderr,
			})
		},
	}
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the authorization URL instead of opening a browser")
	cmd.Flags().BoolVar(&manual, "manual", false, "skip local callback server and read the callback URL or code from stdin")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "maximum time to wait for authorization (default 3m)")
	return cmd
}
