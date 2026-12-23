package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/mikelorant/imprint/internal/oauth"
	"github.com/mikelorant/imprint/internal/tokenstore"
)

// AuthLoginOptions configures interactive OAuth 2.0 login for a package's HTTP
// source.
type AuthLoginOptions struct {
	PackageDir string
	NoBrowser  bool
	Manual     bool
	Timeout    time.Duration
	Input      io.Reader
	Output     io.Writer
	EnvLookup  func(string) (string, bool)
	OpenURL    func(context.Context, string) error // nil uses platform opener
	Transport  http.RoundTripper                   // nil uses default TLS >= 1.2 transport
}

// AuthLogin loads the package configuration, ensures it defines an HTTP source
// with auth, expands source.url and source.auth.*, and runs interactive OAuth
// 2.0 login bound to the expanded source URL's origin. It never expands
// destination or request body/header/query fields.
func AuthLogin(ctx context.Context, opts AuthLoginOptions) error {
	if err := ctx.Err(); err != nil {
		return stageErr(StageConfig, err)
	}
	cfg, err := loadConfig(opts.PackageDir)
	if err != nil {
		return err
	}
	if cfg.Source.Type != "http" || cfg.Source.Auth == nil {
		return stageErr(StageConfig, errors.New("package has no http source with auth configured"))
	}
	lookup := opts.EnvLookup
	if lookup == nil {
		lookup = os.LookupEnv
	}
	targetURL, err := cfg.Source.ExpandURL(lookup)
	if err != nil {
		return stageErr(StageConfig, fmt.Errorf("source.url: %w", err))
	}
	expandedAuth, err := cfg.Source.Auth.Expand(lookup)
	if err != nil {
		return stageErr(StageConfig, err)
	}
	var timeout time.Duration
	if cfg.Source.Timeout != nil {
		timeout = cfg.Source.Timeout.Duration
	}
	store, err := tokenstore.New(expandedAuth.Name)
	if err != nil {
		return stageErr(StageConfig, fmt.Errorf("source.auth: %w", err))
	}
	client, err := oauth.New(oauthConfigFromAuth(expandedAuth, timeout), store)
	if err != nil {
		return stageErr(StageConfig, err)
	}
	client.Transport = opts.Transport
	return client.Login(ctx, oauth.LoginOptions{
		TargetURL: targetURL,
		NoBrowser: opts.NoBrowser,
		Manual:    opts.Manual,
		Timeout:   opts.Timeout,
		Input:     opts.Input,
		Output:    opts.Output,
		OpenURL:   opts.OpenURL,
	})
}
