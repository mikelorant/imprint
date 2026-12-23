package pipeline

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/mikelorant/imprint/internal/config"
	"github.com/mikelorant/imprint/internal/source"
)

// buildHTTPSource expands an HTTP source configuration and constructs a
// source.HTTP. Sources with an auth block fail before expansion or any request
// until OAuth login support is wired to Authorize.
func buildHTTPSource(cfg config.SourceConfig, lookup func(string) (string, bool)) (source.Source, error) {
	var authorize func(context.Context, *http.Request) error
	if cfg.Auth != nil {
		// Authorize will be wired to oauth.Client in a later slice.
		return nil, stageErr(StageAcquire, errors.New("source.auth: login support not wired yet"))
	}
	expanded, err := cfg.ExpandHTTP(lookup)
	if err != nil {
		return nil, stageErr(StageAcquire, err)
	}
	var timeout time.Duration
	if expanded.Timeout != nil {
		timeout = expanded.Timeout.Duration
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
