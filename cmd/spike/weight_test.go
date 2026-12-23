package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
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
	weightGolden      = weightDir + "/fixtures/expected.png"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden image")

// Palette indices of the encoded PNG.
const (
	indexWhite = iota
	indexLightGrey
	indexDarkGrey
	indexBlack
)

// previewWeight runs the CLI on the fixture and returns the PNG it wrote.
func previewWeight(t *testing.T) []byte {
	t.Helper()
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	out := filepath.Join(t.TempDir(), "weight.png")
	err := run(context.Background(), []string{
		"-dir", weightDir, "-data", weightInput, "-generated-at", weightGeneratedAt,
		"-timezone", weightTimezone, "-timeout", "30s", "-out", out,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decodePaletted(t *testing.T, data []byte) *image.Paletted {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	paletted, ok := img.(*image.Paletted)
	if !ok {
		t.Fatalf("decoded %T, want *image.Paletted", img)
	}
	return paletted
}

func TestWeightPreview(t *testing.T) {
	data := previewWeight(t)
	if *updateGolden {
		if err := os.WriteFile(weightGolden, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("IHDR", func(t *testing.T) {
		// Signature (8), chunk length and type (8), then the IHDR fields.
		if string(data[12:16]) != "IHDR" {
			t.Fatalf("first chunk is %q", data[12:16])
		}
		width, height := binary.BigEndian.Uint32(data[16:20]), binary.BigEndian.Uint32(data[20:24])
		if width != 800 || height != 480 || data[24] != 2 || data[25] != 3 {
			t.Errorf("IHDR = %dx%d, bit depth %d, colour type %d; want 800x480, 2, 3",
				width, height, data[24], data[25])
		}
	})

	img := decodePaletted(t, data)
	want := func(t *testing.T, x, y int, index uint8) {
		t.Helper()
		if got := img.ColorIndexAt(x, y); got != index {
			t.Errorf("pixel (%d,%d) has palette index %d, want %d", x, y, got, index)
		}
	}

	t.Run("palette", func(t *testing.T) {
		var got []string
		for _, c := range img.Palette {
			r, g, b, a := c.RGBA()
			got = append(got, fmt.Sprintf("%02x%02x%02x%02x", r>>8, g>>8, b>>8, a>>8))
		}
		if want := []string{"ffffffff", "aaaaaaff", "555555ff", "000000ff"}; !slices.Equal(got, want) {
			t.Errorf("palette = %q, want %q", got, want)
		}
	})
	t.Run("axes", func(t *testing.T) {
		for _, x := range []int{64, 768} {
			want(t, x, 64, indexBlack)
			want(t, x, 425, indexBlack)
			want(t, x-1, 200, indexWhite)
		}
		want(t, 767, 426, indexBlack)
		want(t, 768, 426, indexWhite)
		want(t, 64, 63, indexWhite)
	})
	t.Run("gridlines", func(t *testing.T) {
		for _, y := range []int{64, 155, 245, 336, 426} { // 95 to 75 kg
			want(t, 180, y, indexBlack)
			want(t, 180, y-1, indexWhite)
		}
	})
	t.Run("stipple phase", func(t *testing.T) {
		for y := 380; y < 384; y++ {
			for x := 100; x < 104; x++ { // April
				index := uint8(indexWhite)
				if (x+y)%4 == 0 {
					index = indexLightGrey
				}
				want(t, x, y, index)
				want(t, x+80, y, indexWhite) // May
			}
			// June's band starts at x=225, off the 4px tile grid.
			for x := 240; x < 244; x++ {
				index := uint8(indexWhite)
				if (x+y)%4 == 0 {
					index = indexLightGrey
				}
				want(t, x, y, index)
			}
		}
	})
	t.Run("month boundaries", func(t *testing.T) {
		// The first reading of May to December.
		for _, x := range []int{143, 225, 304, 386, 469, 548, 630, 709} {
			want(t, x, 120, indexDarkGrey)
			want(t, x, 425, indexDarkGrey)
			for _, side := range []int{x - 1, x + 1} {
				if img.ColorIndexAt(side, 120) == indexDarkGrey {
					t.Errorf("boundary at x=%d is wider than one pixel", x)
				}
			}
		}
	})
	t.Run("golden", func(t *testing.T) {
		golden, err := os.ReadFile(weightGolden)
		if err != nil {
			t.Fatal(err)
		}
		expected := decodePaletted(t, golden)
		if expected.Bounds() != img.Bounds() {
			t.Fatalf("golden is %v, render is %v", expected.Bounds(), img.Bounds())
		}
		differing := 0
		for i := range img.Pix {
			if img.Pix[i] != expected.Pix[i] {
				differing++
			}
		}
		if differing != 0 {
			t.Errorf("%d pixels differ from %s; rerun with -update and review the image", differing, weightGolden)
		}
	})
}

func TestEncodePNG(t *testing.T) {
	// Transparent, then the greys either side of each shade boundary.
	src := image.NewRGBA(image.Rect(0, 0, 7, 1))
	for i, grey := range []uint8{213, 212, 128, 127, 43, 42} {
		src.Set(i+1, 0, color.Gray{Y: grey})
	}
	data, err := encodePNG(src)
	if err != nil {
		t.Fatal(err)
	}
	got := decodePaletted(t, data).Pix
	want := []uint8{indexWhite, indexWhite, indexLightGrey, indexLightGrey, indexDarkGrey, indexDarkGrey, indexBlack}
	if !bytes.Equal(got, want) {
		t.Errorf("indices = %v, want %v", got, want)
	}
}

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
	return readingAt(time.Date(2026, time.December, day, 0, 0, 0, 0, time.UTC), value)
}

func readingAt(at time.Time, value float64) string {
	return fmt.Sprintf(`{"timestamp":%d,"value":%g}`, at.Unix(), value)
}

// blackPixels counts the black pixels in r.
func blackPixels(img *image.RGBA, r image.Rectangle) int {
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if img.RGBAAt(x, y) == black {
				n++
			}
		}
	}
	return n
}

// wantEndpointLabels checks for text above each end of a series whose first
// and last points are at the given heights.
func wantEndpointLabels(t *testing.T, img *image.RGBA, first, last int) {
	t.Helper()
	for _, r := range []image.Rectangle{
		image.Rect(72, first-18, 104, first-1), image.Rect(726, last-18, 758, last-1),
	} {
		if blackPixels(img, r) == 0 {
			t.Errorf("no endpoint label in %v", r)
		}
	}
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
		reading(10, 1e300),
		reading(11, -1e300),
		reading(12, 1001),
		reading(1, 81))
	if len(want.Log) != 0 || len(got.Log) != 0 {
		t.Fatalf("script log: %q, %q", want.Log, got.Log)
	}
	if !bytes.Equal(got.Image.Pix, want.Image.Pix) {
		t.Error("ignored readings changed the chart")
	}
}

// The latest reading is in December, so the window opens at midnight on 1 April
// in the render timezone, which is still 31 March in UTC.
func TestWeightHistoryCutoff(t *testing.T) {
	sydney, err := time.LoadLocation(weightTimezone)
	if err != nil {
		t.Fatal(err)
	}
	cutoff := time.Date(2026, time.April, 1, 0, 0, 0, 0, sydney)
	without := renderReadings(t, reading(1, 81), reading(20, 79))
	on := renderReadings(t, readingAt(cutoff, 83), reading(1, 81), reading(20, 79))
	before := renderReadings(t, readingAt(cutoff.Add(-time.Second), 120),
		readingAt(cutoff, 83), reading(1, 81), reading(20, 79))
	if bytes.Equal(on.Image.Pix, without.Image.Pix) {
		t.Error("the reading on the cutoff was dropped")
	}
	if !bytes.Equal(before.Image.Pix, on.Image.Pix) {
		t.Error("the reading before the cutoff was drawn")
	}
}

// Rounding must match the legacy renderer's "%.1f", including exact ties.
func TestWeightFormatMatchesGo(t *testing.T) {
	values := []float64{
		80.25, -0.25, 0.25, 0.75, -0.75, 80.75, -1.25, 999.75, // ties
		80.35, 80.15, 0.05, -0.05, -0.04, 79.96, 80, 0, // not ties
	}
	chart, err := os.ReadFile(weightDir + "/chart.js")
	if err != nil {
		t.Fatal(err)
	}
	list, want := make([]string, len(values)), make([]string, len(values))
	for i, v := range values {
		list[i], want[i] = fmt.Sprint(v), fmt.Sprintf("%.1f", v)
	}
	res := renderPackage(t, writeFiles(t, map[string]string{
		"chart.js": string(chart),
		"index.html": `<style>body { margin: 0 } #chart div { position: absolute; line-height: 10px }</style><div id="chart"></div><script>window.renderContext = {generatedAt: 0};</script>
<script src="chart.js"></script>
<script>console.log([` + strings.Join(list, ",") + `].map(window.formatTenths).join(" "));</script>`,
	}), "index.html")
	line := "log: " + strings.Join(want, " ")
	if !slices.ContainsFunc(res.Log, func(got string) bool { return strings.TrimSpace(got) == line }) {
		t.Errorf("formatted %v as %q, want %q", values, res.Log, line)
	}
}

func TestWeightZeroValueSpan(t *testing.T) {
	res := renderReadings(t, reading(1, 80), reading(20, 80))
	if len(res.Log) != 0 {
		t.Fatalf("script log: %q", res.Log)
	}
	// The range widens to 80-85: a top gridline appears, and the flat series
	// and its labels sit at the bottom.
	wantPixel(t, res.Image, 400, 64, black)
	wantEndpointLabels(t, res.Image, 426, 426)
}

func TestWeightRepeatedTimestamps(t *testing.T) {
	res := renderReadings(t, reading(1, 81), reading(1, 84))
	if len(res.Log) != 0 {
		t.Fatalf("script log: %q", res.Log)
	}
	// No time span: both readings are drawn at the left axis, so the plot holds
	// no series ink, only a label at each value (81 kg and 84 kg on 80-85).
	wantEndpointLabels(t, res.Image, 354, 137)
	if n := blackPixels(res.Image, image.Rect(110, 65, 700, 425)); n != 0 {
		t.Errorf("%d black pixels inside the plot, want 0", n)
	}
	// The header, with the change between the two, matches a spread-out series.
	spread := renderReadings(t, reading(1, 81), reading(20, 84)).Image
	header := spread.PixOffset(0, 60)
	if !bytes.Equal(res.Image.Pix[:header], spread.Pix[:header]) {
		t.Error("header differs from that of the same values a few weeks apart")
	}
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
