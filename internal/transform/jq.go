package transform

import (
	"context"
	"errors"
	"fmt"

	"github.com/itchyny/gojq"
)

// JQ runs a compiled jq program. It is safe for concurrent use.
type JQ struct {
	code *gojq.Code
}

// NewJQ parses and compiles program.
//
// The program is compiled without an environment loader, module loader or input
// iterator: env and $ENV are empty, and import, include and input fail.
func NewJQ(program string) (*JQ, error) {
	query, err := gojq.Parse(program)
	if err != nil {
		return nil, fmt.Errorf("parse jq program: %w", err)
	}
	code, err := gojq.Compile(query)
	if err != nil {
		return nil, fmt.Errorf("compile jq program: %w", err)
	}
	return &JQ{code: code}, nil
}

// Transform runs the program on input, which must hold only the types that
// DecodeJSON produces. The program must emit exactly one value.
func (j *JQ) Transform(ctx context.Context, input any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	values := j.code.RunWithContext(ctx, input)

	output, ok := values.Next()
	if !ok {
		return nil, errors.New("run jq program: no value emitted, want exactly one")
	}
	if err, failed := output.(error); failed {
		return nil, fmt.Errorf("run jq program: %w", err)
	}

	extra, ok := values.Next()
	if !ok {
		return output, nil
	}
	if err, failed := extra.(error); failed {
		return nil, fmt.Errorf("run jq program: %w", err)
	}
	return nil, errors.New("run jq program: several values emitted, want exactly one")
}
