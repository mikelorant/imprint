package transform

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func mustJQ(t *testing.T, program string) *JQ {
	t.Helper()
	jq, err := NewJQ(program)
	if err != nil {
		t.Fatal(err)
	}
	return jq
}

func TestJQEmitsOneValue(t *testing.T) {
	input, err := DecodeJSON([]byte(`{"n": 9007199254740993}`))
	if err != nil {
		t.Fatal(err)
	}
	for program, want := range map[string]any{
		".n":      json.Number("9007199254740993"),
		".n + 0":  9007199254740993,
		".n * .n": new(big.Int).Mul(big.NewInt(9007199254740993), big.NewInt(9007199254740993)),
		"[1, 2]":  []any{1, 2},
		"null":    nil,
	} {
		t.Run(program, func(t *testing.T) {
			got, err := mustJQ(t, program).Transform(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %#v, want %#v", got, want)
			}
		})
	}
}

func TestJQRejectsRunFailures(t *testing.T) {
	for name, program := range map[string]string{
		"no value":        "empty",
		"several values":  "1, 2",
		"endless values":  "repeat(1)",
		"error":           `error("boom")`,
		"error after one": `1, error("boom")`,
		"halt":            "halt",
		"NaN":             "nan",
		"infinite":        "infinite",
		"nested NaN":      "[1, {a: nan}]",
		"nested infinite": "{a: [-infinite]}",
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := mustJQ(t, program).Transform(context.Background(), nil); err == nil {
				t.Errorf("got %#v, want an error", got)
			}
		})
	}
}

func TestJQStopsWhenContextEnds(t *testing.T) {
	for name, program := range map[string]string{
		"running program": "until(false; .)",
		// Two to the power of 60 leaves in 60 shared arrays.
		"walking result": "reduce range(60) as $i (0; [., .])",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()

			_, err := mustJQ(t, program).Transform(ctx, nil)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("got %v, want context.DeadlineExceeded", err)
			}
		})
	}
}

func TestJQExposesNoEnvironment(t *testing.T) {
	t.Setenv("IMPRINT_SECRET", "hunter2")

	got, err := mustJQ(t, "[env, $ENV]").Transform(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{map[string]any{}, map[string]any{}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want two empty objects", got)
	}
}

func TestNewJQRejectsBadPrograms(t *testing.T) {
	// A module that exists, so only the missing loader can refuse it.
	dir := t.TempDir()
	module := filepath.Join(dir, "secret.jq")
	if err := os.WriteFile(module, []byte("def value: 1;"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	for name, program := range map[string]string{
		"empty":              "",
		"syntax error":       ".[",
		"undefined function": "nosuchfunction",
		"undefined variable": "$nosuchvariable",
		"import":             `import "secret" as s; s::value`,
		"import data":        `import "secret" as $s; $s`,
		"include":            `include "secret"; value`,
		"input":              "input",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewJQ(program); err == nil {
				t.Errorf("compiled %q, want an error", program)
			}
		})
	}
}

func TestJQCannotReadModuleMetadata(t *testing.T) {
	_, err := mustJQ(t, `"secret" | modulemeta`).Transform(context.Background(), nil)
	if err == nil {
		t.Error("modulemeta succeeded, want an error")
	}
}
