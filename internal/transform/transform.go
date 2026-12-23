// Package transform turns a decoded source document into the value a
// presentation consumes.
package transform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Transformer maps one decoded JSON value to another.
type Transformer interface {
	Transform(context.Context, any) (any, error)
}

// Identity passes its input through unchanged.
type Identity struct{}

// Transform returns input, or the context's error when it is already done.
func (Identity) Transform(ctx context.Context, input any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return input, nil
}

// DecodeJSON decodes data holding exactly one JSON document. Numbers are kept
// as json.Number so that no precision is lost before a transform reads them.
func DecodeJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	var value any
	if err := decoder.Decode(&value); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("decode JSON: empty input")
		}
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("decode JSON: trailing data after the document")
	}
	return value, nil
}
