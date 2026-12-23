package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/mikelorant/imprint/internal/config"
	"github.com/mikelorant/imprint/internal/oauth"
	"github.com/mikelorant/imprint/internal/source"
	"github.com/mikelorant/imprint/internal/tokenstore"
)

// buildHTTPSource expands an HTTP source configuration and constructs a
// source.HTTP. When auth is configured, it loads the tokenstore record before
// expanding or contacting the source so missing logins fail with an actionable
// message, then wires oauth.OAuth2.Authorize to source.HTTP.Authorize.
func buildHTTPSource(ctx context.Context, opts Options, cfg config.SourceConfig, lookup func(string) (string, bool)) (source.Source, error) {
	var (
		store *tokenstore.Store
		rec   tokenstore.Record
	)
	if cfg.Auth != nil {
		var err error
		store, err = tokenstore.New(cfg.Auth.Name)
		if err != nil {
			return nil, stageErr(StageAcquire, fmt.Errorf("source.auth: %w", err))
		}
		rec, err = store.Load(ctx)
		if err != nil {
			if errors.Is(err, tokenstore.ErrNotFound) {
				return nil, stageErr(StageAcquire, fmt.Errorf("source.auth: not logged in; run `imprint auth login %s`", opts.PackageDir))
			}
			return nil, stageErr(StageAcquire, fmt.Errorf("source.auth: %w", err))
		}
	}

	expanded, err := cfg.ExpandHTTP(lookup)
	if err != nil {
		return nil, stageErr(StageAcquire, err)
	}
	var timeout time.Duration
	if expanded.Timeout != nil {
		timeout = expanded.Timeout.Duration
	}

	var authorize func(context.Context, *http.Request) error
	if cfg.Auth != nil {
		expandedAuth, err := cfg.Auth.Expand(lookup)
		if err != nil {
			return nil, stageErr(StageAcquire, err)
		}
		oauthCfg := oauthConfigFromAuth(expandedAuth, timeout)
		client, err := oauth.New(oauthCfg, store)
		if err != nil {
			return nil, stageErr(StageAcquire, err)
		}
		// Check endpoint pinning early so mismatches surface clearly instead of
		// being collapsed by source.HTTP; OAuth2.Token re-checks under lock.
		if origin, err := oauth.CanonicalOrigin(expanded.URL); err == nil {
			if tokenURL, tErr := oauth.CanonicalTokenURL(oauthCfg.TokenURL); tErr == nil {
				if err := rec.CheckEndpoint(origin, tokenURL); err != nil {
					return nil, stageErr(StageAcquire, fmt.Errorf("source.auth: %w", err))
				}
			}
		}
		authorize = client.Authorize
	}

	return source.HTTP{
		URL:       expanded.URL,
		Method:    expanded.Method,
		Headers:   expanded.Headers,
		Query:     expanded.Query,
		Form:      expanded.Form,
		JSON:      expanded.JSON,
		Timeout:   timeout,
		MaxBytes:  sourceMaxBytes(expanded),
		Authorize: authorize,
	}, nil
}

func oauthConfigFromAuth(auth config.AuthConfig, timeout time.Duration) oauth.Config {
	return oauth.Config{
		Name:            auth.Name,
		ClientID:        auth.ClientID,
		ClientSecret:    auth.ClientSecret,
		AuthorizeURL:    auth.AuthorizeURL,
		TokenURL:        auth.TokenURL,
		RedirectURL:     auth.RedirectURL,
		Scope:           auth.Scope,
		AuthorizeParams: auth.AuthorizeParams,
		TokenParams:     auth.TokenParams,
		TokenRoot:       auth.TokenRoot,
		StatusCheck: oauth.StatusExpectation{
			Field: auth.TokenStatusField,
			Value: auth.TokenStatusOK,
		},
		ClientAuth: oauth.ClientAuthMethod(auth.ClientAuth),
		PKCE:       auth.PKCEEnabled(),
		Timeout:    timeout,
	}
}
