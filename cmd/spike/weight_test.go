package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	weightDir         = "../../examples/weight"
	weightInput       = weightDir + "/fixtures/input.json"
	weightGeneratedAt = "2026-12-23T14:00:00+11:00"
	weightTimezone    = "Australia/Sydney"
)

// weightView loads dataPath with the fixed test clock and timezone.
func weightView(t *testing.T, dataPath string) *documentView {
	t.Helper()
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	view, err := loadView(dataPath, weightGeneratedAt, weightTimezone, 800, 480)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func renderWeight(t *testing.T, dataPath string) renderResult {
	t.Helper()
	res, err := render(context.Background(), renderOptions{
		Dir: weightDir, HTML: "index.html", Width: 800, Height: 480,
		Timeout: 30 * time.Second, View: weightView(t, dataPath),
	})
	if err != nil {
		t.Fatalf("render weight: %v\nlog: %q", err, res.Log)
	}
	if len(res.Refused) != 0 {
		t.Errorf("refused requests: %q", res.Refused)
	}
	return res
}

// renderReadings renders the weight package over the given JSON array items.
func renderReadings(t *testing.T, readings ...string) renderResult {
	t.Helper()
	data := fmt.Sprintf(`{"title":"WEIGHT","unit":"KG","readings":[%s]}`, strings.Join(readings, ","))
	dir := writeFiles(t, map[string]string{"input.json": data})
	return renderWeight(t, filepath.Join(dir, "input.json"))
}

func reading(day int, value float64) string {
	return fmt.Sprintf(`{"timestamp":%d,"value":%g}`,
		time.Date(2026, time.December, day, 0, 0, 0, 0, time.UTC).Unix(), value)
}

func TestWeightUnusableAndOldReadingsAreIgnored(t *testing.T) {
	want := renderReadings(t, reading(1, 81), reading(20, 79))
	got := renderReadings(t,
		reading(20, 79),
		`{"timestamp":1796083200,"value":null}`,
		`{"timestamp":1796083200,"value":"80"}`,
		`{"value":80}`,
		`null`,
		`{"timestamp":1e300,"value":80}`,
		`{"timestamp":1743465600,"value":120}`, // April 2025, before the history window
		reading(1, 81))
	if len(want.Log) != 0 || len(got.Log) != 0 {
		t.Fatalf("script log: %q, %q", want.Log, got.Log)
	}
	if !bytes.Equal(got.Image.Pix, want.Image.Pix) {
		t.Error("ignored readings changed the chart")
	}
}

func TestWeightZeroValueSpan(t *testing.T) {
	res := renderReadings(t, reading(1, 80), reading(20, 80))
	if len(res.Log) != 0 {
		t.Fatalf("script log: %q", res.Log)
	}
	// The range widens to 80-85, so the flat series lies on the bottom axis.
	wantPixel(t, res.Image, 400, 64, black)
	wantPixel(t, res.Image, 400, 426, black)
}

func TestWeightRepeatedTimestamps(t *testing.T) {
	res := renderReadings(t, reading(1, 81), reading(1, 84))
	if len(res.Log) != 0 {
		t.Fatalf("script log: %q", res.Log)
	}
	// No time span: both readings are drawn at the left axis.
	wantPixel(t, res.Image, 64, 200, black)
}

func TestWeightTooFewReadings(t *testing.T) {
	for name, readings := range map[string][]string{"none": nil, "one": {reading(1, 80)}} {
		t.Run(name, func(t *testing.T) {
			res := renderReadings(t, readings...)
			if !slices.ContainsFunc(res.Log, func(line string) bool {
				return strings.Contains(line, "need at least two readings")
			}) {
				t.Errorf("log does not report too few readings: %q", res.Log)
			}
			wantPixel(t, res.Image, 64, 200, white)
		})
	}
}

func TestComposeEscapesData(t *testing.T) {
	out, err := compose("t", []byte(`<script>window.data = {{ .Data }};</script>`),
		&documentView{Data: map[string]any{"title": "</script><script>alert(1)//"}})
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(out, []byte("</script>")); n != 1 {
		t.Errorf("data closed the script element: %s", out)
	}
}

func TestLoadViewRejectsBadData(t *testing.T) {
	for name, data := range map[string]string{
		"malformed":  `{`,
		"two values": `{} {}`,
		"non-finite": `{"value":1e999}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "input.json")
			if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := loadView(path, weightGeneratedAt, weightTimezone, 800, 480); err == nil {
				t.Errorf("accepted %s", data)
			}
		})
	}
}
