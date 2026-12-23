package transform

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

var (
	_ Transformer = Identity{}
	_ Transformer = (*JQ)(nil)
)

func TestDecodeJSONKeepsNumberPrecision(t *testing.T) {
	got, err := DecodeJSON([]byte(" [9007199254740993, 0.1000000000000000000001] \n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []any{json.Number("9007199254740993"), json.Number("0.1000000000000000000001")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

func TestDecodeJSONRejectsAnythingButOneDocument(t *testing.T) {
	for name, data := range map[string]string{
		"empty":            "",
		"whitespace":       " \n",
		"truncated":        `{"a":`,
		"second document":  `{} {}`,
		"trailing garbage": `{} x`,
		"trailing bracket": `{}]`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := DecodeJSON([]byte(data)); err == nil {
				t.Errorf("decoded %q as %#v, want an error", data, got)
			}
		})
	}
}

func TestIdentityReturnsInput(t *testing.T) {
	input := map[string]any{"a": json.Number("1")}
	got, err := Identity{}.Transform(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, input) {
		t.Errorf("got %#v, want %#v", got, input)
	}
}

func TestTransformsHonourCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, transformer := range map[string]Transformer{
		"identity": Identity{},
		"jq":       mustJQ(t, "."),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := transformer.Transform(ctx, nil); !errors.Is(err, context.Canceled) {
				t.Errorf("got %v, want context.Canceled", err)
			}
		})
	}
}
