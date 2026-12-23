package transform

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

const weightPackage = "../../examples/weight/"

func weightJQ(t *testing.T) *JQ {
	t.Helper()
	program, err := os.ReadFile(weightPackage + "transform.jq")
	if err != nil {
		t.Fatal(err)
	}
	return mustJQ(t, string(program))
}

func weightFixture(t *testing.T, name string) any {
	t.Helper()
	data, err := os.ReadFile(weightPackage + "fixtures/" + name)
	if err != nil {
		t.Fatal(err)
	}
	value, err := DecodeJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func transformWeight(t *testing.T, input any) string {
	t.Helper()
	output, err := weightJQ(t).Transform(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(output)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestWeightTransformNormalisesMeasureGroups(t *testing.T) {
	got := transformWeight(t, weightFixture(t, "withings-measures.json"))
	want := `{"readings":[` +
		`{"timestamp":1767225600,"value":90},` +
		`{"timestamp":1796083200,"value":80.15},` +
		`{"timestamp":1796169600,"value":79.9},` +
		`{"timestamp":1796342400,"value":80}],` +
		`"title":"WEIGHT","unit":"KG"}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestWeightTransformMatchesChartInputShape(t *testing.T) {
	output, err := DecodeJSON([]byte(transformWeight(t, weightFixture(t, "withings-measures.json"))))
	if err != nil {
		t.Fatal(err)
	}
	got, want := shape(t, output), shape(t, weightFixture(t, "input.json"))
	if !slices.Equal(got, want) {
		t.Errorf("got shape %v, want %v", got, want)
	}
}

// shape lists the keys and JSON types of a chart input and its first reading.
func shape(t *testing.T, input any) []string {
	t.Helper()
	document := input.(map[string]any)
	reading := document["readings"].([]any)[0].(map[string]any)

	var fields []string
	for prefix, object := range map[string]map[string]any{"": document, "reading.": reading} {
		for _, key := range slices.Sorted(maps.Keys(object)) {
			var kind string
			switch object[key].(type) {
			case string:
				kind = "string"
			case json.Number:
				kind = "number"
			case []any:
				kind = "array"
			default:
				t.Fatalf("unexpected %T at %s%s", object[key], prefix, key)
			}
			fields = append(fields, prefix+key+" "+kind)
		}
	}
	slices.Sort(fields)
	return fields
}

func TestWeightTransformNormalisesEnvelope(t *testing.T) {
	want := transformWeight(t, weightFixture(t, "withings-measures.json"))
	got := transformWeight(t, weightFixture(t, "withings-measures-envelope.json"))
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	for name, data := range map[string]string{
		"more omitted": `{"status": 0, "body": {"measuregrps": [{"date": 1796342400, "measures": [{"type": 1, "value": 80, "unit": 0}]}]}}`,
		"more zero":    `{"status": 0, "body": {"more": 0, "measuregrps": [{"date": 1796342400, "measures": [{"type": 1, "value": 80, "unit": 0}]}]}}`,
		"more false":   `{"status": 0, "body": {"more": false, "measuregrps": [{"date": 1796342400, "measures": [{"type": 1, "value": 80, "unit": 0}]}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			input, err := DecodeJSON([]byte(data))
			if err != nil {
				t.Fatal(err)
			}
			got := transformWeight(t, input)
			want := `{"readings":[{"timestamp":1796342400,"value":80}],"title":"WEIGHT","unit":"KG"}`
			if got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		})
	}
}

func TestWeightTransformRejectsUnusableInput(t *testing.T) {
	for name, data := range map[string]string{
		"missing value":   `{"measuregrps": [{"date": 1, "measures": [{"type": 1, "unit": 0}]}]}`,
		"missing unit":    `{"measuregrps": [{"date": 1, "measures": [{"type": 1, "value": 80}]}]}`,
		"missing date":    `{"measuregrps": [{"measures": [{"type": 1, "value": 80, "unit": 0}]}]}`,
		"string date":     `{"measuregrps": [{"date": "2026", "measures": [{"type": 1, "value": 80, "unit": 0}]}]}`,
		"string value":    `{"measuregrps": [{"date": 1, "measures": [{"type": 1, "value": "80", "unit": 0}]}]}`,
		"repeated string": `{"measuregrps": [{"date": 1, "measures": [{"type": 1, "value": "8", "unit": 1}]}]}`,
		"string unit":     `{"measuregrps": [{"date": 1, "measures": [{"type": 1, "value": 80, "unit": "0"}]}]}`,
		"infinite weight": `{"measuregrps": [{"date": 1, "measures": [{"type": 1, "value": 80, "unit": 400}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			input, err := DecodeJSON([]byte(data))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := weightJQ(t).Transform(context.Background(), input); err == nil {
				t.Errorf("got %#v, want an error", got)
			}
		})
	}
}

func TestWeightTransformRejectsBadEnvelope(t *testing.T) {
	for name, tc := range map[string]struct {
		data string
		want string
	}{
		"non-zero status without body": {
			data: `{"status": 401, "error": "invalid_token"}`,
			want: "status 401",
		},
		"non-zero status with empty body": {
			data: `{"status": 601, "body": {}}`,
			want: "status 601",
		},
		"non-zero status with measuregrps": {
			data: `{"status": 100, "body": {"measuregrps": []}}`,
			want: "status 100",
		},
		"missing status": {
			data: `{"body": {"measuregrps": []}}`,
			want: "status missing",
		},
		"string status": {
			data: `{"status": "0", "body": {"measuregrps": []}}`,
			want: "status 0",
		},
		"missing body": {
			data: `{"status": 0}`,
			want: "body is not an object",
		},
		"null body": {
			data: `{"status": 0, "body": null}`,
			want: "body is not an object",
		},
		"more equals 1": {
			data: `{"status": 0, "body": {"more": 1, "offset": 100, "measuregrps": []}}`,
			want: "more=1",
		},
		"more equals true": {
			data: `{"status": 0, "body": {"more": true, "measuregrps": []}}`,
			want: "more=true",
		},
	} {
		t.Run(name, func(t *testing.T) {
			input, err := DecodeJSON([]byte(tc.data))
			if err != nil {
				t.Fatal(err)
			}
			got, err := weightJQ(t).Transform(context.Background(), input)
			if err == nil {
				t.Fatalf("got %#v, want error containing %q", got, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got error %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}
