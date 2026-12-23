package integration

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mikelorant/imprint/internal/compose"
	"github.com/mikelorant/imprint/internal/encode"
	"github.com/mikelorant/imprint/internal/pipeline"
	"github.com/mikelorant/imprint/internal/render"
	"github.com/mikelorant/imprint/internal/transform"
)

const (
	weightDir            = "../examples/weight"
	weightInput          = weightDir + "/fixtures/input.json"
	weightWithingsInput  = "fixtures/withings-input.json"
	weightGeneratedAt    = "2026-12-23T14:00:00+11:00"
	weightTimezone       = "Australia/Sydney"
	weightGolden         = weightDir + "/fixtures/expected.png"
	weightRenderTimeout  = 30 * time.Second
)

var (
	updateGolden = flag.Bool("update", false, "rewrite the golden image")

	white = color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	grey  = color.RGBA{R: 0x55, G: 0x55, B: 0x55, A: 0xff}
	black = color.RGBA{R: 0x00, G: 0x00, B: 0x00, A: 0xff}
)

// Palette indices of the encoded PNG.
const (
	indexWhite = iota
	indexLightGrey
	indexDarkGrey
	indexBlack
)

type renderResult struct {
	Image   *image.RGBA
	Log     []string
	Refused []string
}

type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	var line string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "line" {
			line = a.Value.String()
			return false
		}
		return true
	})
	if line != "" {
		c.mu.Lock()
		c.lines = append(c.lines, line)
		c.mu.Unlock()
	}
	return nil
}

func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

func (c *logCapture) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.lines)
}

func weightGenTime(t testing.TB) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, weightGeneratedAt)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func weightLocation(t testing.TB) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(weightTimezone)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func wantPixel(t *testing.T, img *image.RGBA, x, y int, want color.RGBA) {
	t.Helper()
	if got := img.RGBAAt(x, y); got != want {
		t.Errorf("pixel (%d,%d) = %v, want %v", x, y, got, want)
	}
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

// previewWeight runs the full pipeline using the local Withings envelope fixture
// so it never touches the live HTTP source or destination.
func previewWeight(t *testing.T, tz string) []byte {
	t.Helper()
	t.Setenv("TZ", tz)
	at := weightGenTime(t)
	artifact, err := pipeline.Render(context.Background(), pipeline.Options{
		PackageDir:  weightDir,
		FixturePath: weightWithingsInput,
		GeneratedAt: &at,
		EnvLookup: func(key string) (string, bool) {
			if key == "TZ" {
				return tz, true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return artifact.Bytes
}

func TestWeightValidate(t *testing.T) {
	if err := pipeline.Validate(context.Background(), weightDir); err != nil {
		t.Fatalf("validate examples/weight: %v", err)
	}
}

func TestWeightPreview(t *testing.T) {
	data := previewWeight(t, weightTimezone)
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
	artifact, err := (encode.PNG{Width: 7, Height: 1, Palette: encode.DisplayPalette}).Encode(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	got := decodePaletted(t, artifact.Bytes).Pix
	want := []uint8{indexWhite, indexWhite, indexLightGrey, indexLightGrey, indexDarkGrey, indexDarkGrey, indexBlack}
	if !bytes.Equal(got, want) {
		t.Errorf("indices = %v, want %v", got, want)
	}
}

func composeAndRender(t *testing.T, dir, templatePath string, data any) (renderResult, error) {
	t.Helper()
	loc := weightLocation(t)
	composer, err := compose.NewHTMLTemplate(dir, templatePath, true, weightRenderTimeout, loc)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := composer.Compose(context.Background(), data, compose.RenderContext{
		GeneratedAt: weightGenTime(t).Unix(),
		Timezone:    weightTimezone,
		Width:       800,
		Height:      480,
	})
	if err != nil {
		t.Fatal(err)
	}
	capture := &logCapture{}
	renderer := &render.WebEngine{Logger: slog.New(capture)}
	img, err := renderer.Render(context.Background(), doc)
	if err != nil {
		var rerr *render.Error
		if errors.As(err, &rerr) {
			return renderResult{Image: rerr.Image, Log: rerr.Log, Refused: rerr.Refused}, err
		}
		return renderResult{Log: capture.snapshot()}, err
	}
	rgba, ok := img.(*image.RGBA)
	if !ok {
		t.Fatalf("rendered %T, want *image.RGBA", img)
	}
	return renderResult{Image: rgba, Log: capture.snapshot()}, nil
}

func decodeDataFile(t *testing.T, dataPath string) any {
	t.Helper()
	raw, err := os.ReadFile(dataPath)
	if err != nil {
		t.Fatal(err)
	}
	data, err := transform.DecodeJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func renderWeight(t *testing.T, dataPath string) renderResult {
	t.Helper()
	return renderWeightPackage(t, weightDir, dataPath)
}

func renderWeightPackage(t *testing.T, dir, dataPath string) renderResult {
	t.Helper()
	res, err := composeAndRender(t, dir, "index.html", decodeDataFile(t, dataPath))
	if err != nil {
		t.Fatalf("render weight: %v\nlog: %q", err, res.Log)
	}
	if len(res.Refused) != 0 {
		t.Errorf("refused requests: %q", res.Refused)
	}
	return res
}

func renderPackage(t *testing.T, dir, templatePath string) renderResult {
	t.Helper()
	res, err := composeAndRender(t, dir, templatePath, nil)
	if err != nil {
		t.Fatalf("render package: %v\nlog: %q", err, res.Log)
	}
	return res
}

// renderReadings renders the weight package over the given JSON array items.
func renderReadings(t *testing.T, readings ...string) renderResult {
	t.Helper()
	return renderWeight(t, writeReadings(t, readings...))
}

// writeReadings writes a data file holding the given JSON array items.
func writeReadings(t *testing.T, readings ...string) string {
	t.Helper()
	data := fmt.Sprintf(`{"title":"WEIGHT","unit":"KG","readings":[%s]}`, strings.Join(readings, ","))
	return filepath.Join(writeFiles(t, map[string]string{"input.json": data}), "input.json")
}

// narrowedPackage copies the weight package and sets its history window.
func narrowedPackage(t *testing.T, months string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(weightDir)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "index.html")
	html, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const element = `<div id="chart">`
	if !bytes.Contains(html, []byte(element)) {
		t.Fatalf("index.html has no %s", element)
	}
	narrowed := bytes.Replace(html, []byte(element),
		[]byte(`<div id="chart" data-history-months="`+months+`">`), 1)
	if err := os.WriteFile(path, narrowed, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// renderNarrowed renders the readings with an eight month history window.
func renderNarrowed(t *testing.T, readings ...string) renderResult {
	t.Helper()
	return renderWeightPackage(t, narrowedPackage(t, "8"), writeReadings(t, readings...))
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

// By default the chart covers everything recorded, here two years.
func TestWeightShowsAllRecordedHistory(t *testing.T) {
	day := func(year int, month time.Month, d int) time.Time {
		return time.Date(year, month, d, 0, 0, 0, 0, time.UTC)
	}
	first, middle, last := day(2024, time.December, 20), day(2026, time.June, 5), day(2026, time.December, 20)
	res := renderReadings(t, readingAt(first, 83), readingAt(day(2025, time.June, 10), 82),
		readingAt(middle, 81), readingAt(last, 79))
	if len(res.Log) != 0 {
		t.Fatalf("script log: %q", res.Log)
	}
	// Each reading starts its own band, including the one in the same calendar
	// month as the reading before it, a year earlier.
	for _, at := range []time.Time{day(2025, time.June, 10), middle} {
		x := 64 + int(float64(at.Sub(first))/float64(last.Sub(first))*704)
		wantPixel(t, res.Image, x, 100, grey)
	}
}

// Ten years of daily readings must fit in the engine's script heap.
func TestWeightTenYearsOfDailyReadings(t *testing.T) {
	var readings []string
	end := time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC)
	for days := 3650; days >= 0; days-- {
		readings = append(readings, readingAt(end.AddDate(0, 0, -days), float64(80+days%7)))
	}
	res := renderReadings(t, readings...)
	if len(res.Log) != 0 {
		t.Fatalf("script log: %q", res.Log)
	}
	// A weekly swing of 6 kg between so many readings fills 80 to 86 kg (on a
	// 80 to 90 scale) across the whole plot.
	for _, x := range []int{65, 400, 767} {
		wantPixel(t, res.Image, x, 300, black)
	}
}

// A narrowed window opens on the first day of the latest reading's month, less
// the months set. Here that is midnight on 1 April in the render timezone,
// which is still 31 March in UTC.
func TestWeightNarrowedHistoryWindow(t *testing.T) {
	sydney := weightLocation(t)
	cutoff := time.Date(2026, time.April, 1, 0, 0, 0, 0, sydney)
	without := renderNarrowed(t, reading(1, 81), reading(20, 79))
	on := renderNarrowed(t, readingAt(cutoff, 83), reading(1, 81), reading(20, 79))
	before := []string{readingAt(cutoff.Add(-time.Second), 120),
		readingAt(cutoff, 83), reading(1, 81), reading(20, 79)}
	if bytes.Equal(on.Image.Pix, without.Image.Pix) {
		t.Error("the reading on the cutoff was dropped")
	}
	if !bytes.Equal(renderNarrowed(t, before...).Image.Pix, on.Image.Pix) {
		t.Error("the reading before the cutoff was drawn")
	}
	if bytes.Equal(renderReadings(t, before...).Image.Pix, on.Image.Pix) {
		t.Error("the default window dropped the reading before the cutoff")
	}
}

func TestWeightRejectsBadHistoryWindow(t *testing.T) {
	data := writeReadings(t, reading(1, 81), reading(20, 79))
	for _, months := range []string{"", "0", "-1", "1.5", "all"} {
		t.Run(months, func(t *testing.T) {
			got := weightDiagnostics(t, narrowedPackage(t, months), data)
			if !strings.Contains(got, "data-history-months must be") {
				t.Errorf("diagnostics do not reject %q: %q", months, got)
			}
		})
	}
}

const childOutEnv = "IMPRINT_WEIGHT_TEST_OUT"

// Go reads TZ once, at start, so each environment needs its own process.
func TestWeightTimezoneFromEnvironment(t *testing.T) {
	if out := os.Getenv(childOutEnv); out != "" {
		at := weightGenTime(t)
		artifact, err := pipeline.Render(context.Background(), pipeline.Options{
			PackageDir:  weightDir,
			FixturePath: weightWithingsInput,
			GeneratedAt: &at,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, artifact.Bytes, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	renderTZ := func(t *testing.T, tz string) []byte {
		t.Helper()
		out := filepath.Join(t.TempDir(), "weight.png")
		cmd := exec.Command(os.Args[0], "-test.run=^TestWeightTimezoneFromEnvironment$")
		cmd.Env = append(os.Environ(), "TZ="+tz, childOutEnv+"="+out)
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("TZ=%s: %v\n%s", tz, err, log)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	golden, err := os.ReadFile(weightGolden)
	if err != nil {
		t.Fatal(err)
	}
	const other = "America/Los_Angeles"
	sydney, losAngeles := renderTZ(t, weightTimezone), renderTZ(t, other)
	if !bytes.Equal(sydney, golden) {
		t.Error("TZ=" + weightTimezone + " does not render the golden image")
	}
	if bytes.Equal(losAngeles, golden) {
		t.Error("TZ=" + other + " renders as " + weightTimezone)
	}
}

// monthly returns a reading on the first of each month from from to to.
func monthly(from, to time.Time) []string {
	var readings []string
	for at := from; !at.After(to); at = at.AddDate(0, 1, 0) {
		readings = append(readings, readingAt(at, 80))
	}
	return readings
}

func noonUTC(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 12, 0, 0, 0, time.UTC)
}

// monthLabels returns the horizontal extent of each run of ink in the month
// label row. A gap of three columns or more ends a run: letters are closer.
func monthLabels(t *testing.T, res renderResult) []image.Rectangle {
	t.Helper()
	if len(res.Log) != 0 {
		t.Fatalf("script log: %q", res.Log)
	}
	var runs []image.Rectangle
	for x := range 800 {
		column := image.Rect(x, 436, x+1, 456)
		inked := false
		for y := column.Min.Y; y < column.Max.Y; y++ {
			inked = inked || res.Image.RGBAAt(x, y) != white
		}
		switch {
		case !inked:
		case len(runs) > 0 && x-runs[len(runs)-1].Max.X < 3:
			runs[len(runs)-1].Max.X = x + 1
		default:
			runs = append(runs, column)
		}
	}
	return runs
}

func TestWeightThinnedMonthLabelsKeepApart(t *testing.T) {
	// Ten years leave under 6px a month, so most labels are hidden. Those left
	// must not run together: each run of ink is then one name.
	runs := monthLabels(t, renderReadings(t, monthly(noonUTC(2016, time.December, 1), noonUTC(2026, time.December, 1))...))
	if len(runs) < 6 {
		t.Errorf("%d month labels %v, want at least 6", len(runs), runs)
	}
	for _, r := range runs {
		if r.Dx() > widestMonthLabel+2 || r.Max.X > 800 {
			t.Errorf("labels run together or leave the canvas at %v", r)
		}
	}
}

// The widest month name, September, is 76px.
const widestMonthLabel = 76

func TestWeightManyMonthLabelsDoNotOverlap(t *testing.T) {
	// 25 months, about 29px each.
	runs := monthLabels(t, renderReadings(t, monthly(noonUTC(2024, time.December, 1), noonUTC(2026, time.December, 1))...))
	if len(runs) < 6 {
		t.Errorf("%d month labels %v, want at least 6", len(runs), runs)
	}
	for _, r := range runs {
		if r.Dx() > widestMonthLabel+2 || r.Max.X > 800 {
			t.Errorf("labels overlap or leave the canvas at %v", r)
		}
	}
}

func TestWeightShortFirstMonthLabelMovesLeft(t *testing.T) {
	readings := append([]string{readingAt(noonUTC(2025, time.September, 30), 80)},
		monthly(noonUTC(2025, time.October, 1), noonUTC(2026, time.May, 1))...)
	readings = append(readings, readingAt(noonUTC(2026, time.May, 31), 80))
	runs := monthLabels(t, renderReadings(t, readings...))
	if len(runs) != 9 {
		t.Fatalf("%d month labels %v, want September to May", len(runs), runs)
	}
	// Centred on its one day band, September would cover x=27 to 103.
	if runs[0].Min.X > 8 || runs[0].Max.X > 82 || runs[0].Dx() > widestMonthLabel+2 {
		t.Errorf("September is at %v, want it left of its usual place", runs[0])
	}
}

func TestWeightShortLastMonthLabelMovesRight(t *testing.T) {
	// 16 months of about 47px, then May on the right axis, against April.
	runs := monthLabels(t, renderReadings(t, monthly(noonUTC(2025, time.January, 1), noonUTC(2026, time.May, 1))...))
	if len(runs) < 2 {
		t.Fatalf("month labels: %v", runs)
	}
	// Centred on the axis, May would start at x=752.
	if last := runs[len(runs)-1]; last.Min.X < 763 || last.Max.X > 800 || last.Dx() > 35 {
		t.Errorf("May is at %v of %v, want it right of its usual place", last, runs)
	}
}

func TestWeightShortLastMonthLabelWithoutRoomIsAbbreviated(t *testing.T) {
	// September is one point on the right axis: neither there nor nudged is
	// there room for its name beside August, but there is for "Sep".
	runs := monthLabels(t, renderReadings(t, monthly(noonUTC(2026, time.January, 1), noonUTC(2026, time.September, 1))...))
	if len(runs) != 9 {
		t.Fatalf("%d month labels %v, want January to September", len(runs), runs)
	}
	if last := runs[8]; last.Dx() > 30 || last.Max.X > 800 {
		t.Errorf("September is at %v, want it shortened", last)
	}
}

func TestWeightLastMonthLabelStaysOnCanvas(t *testing.T) {
	runs := monthLabels(t, renderReadings(t, monthly(noonUTC(2026, time.August, 1), noonUTC(2026, time.September, 1))...))
	if len(runs) != 2 {
		t.Fatalf("month labels: %v, want August and September", runs)
	}
	// Centred on the axis, September would be cut off at x=800, and moving it
	// left would take it out of its band.
	if r := runs[1]; r.Min.X < 750 || r.Max.X > 800 || r.Dx() > 30 {
		t.Errorf("September is at %v, want it shortened", r)
	}
}

// labelProbe logs the left edge of each month boundary, then the left edge,
// width and character of each box in the month label row.
const labelProbe = `<script>
  var boundaries = [], letters = [];
  document.querySelectorAll("#chart div").forEach(function (el) {
    var left = parseInt(el.style.left, 10);
    if (el.className === "boundary") boundaries.push(left);
    if (el.style.top === "436px") {
      letters.push({ left: left, width: Math.round(el.getBoundingClientRect().width), c: el.textContent });
    }
  });
  console.log(JSON.stringify({ boundaries: boundaries, letters: letters }));
</script>`

type monthLabel struct {
	name string
	mid  float64
}

// probeMonthLabels renders the readings and returns the left edge of each month
// band and the month labels as drawn.
func probeMonthLabels(t *testing.T, readings []string) ([]int, []monthLabel) {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(weightDir)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "index.html")
	html, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	probed := bytes.Replace(html, []byte("</body>"), []byte(labelProbe+"</body>"), 1)
	if err := os.WriteFile(path, probed, 0o644); err != nil {
		t.Fatal(err)
	}
	res := renderWeightPackage(t, dir, writeReadings(t, readings...))
	if len(res.Log) != 1 {
		t.Fatalf("script log: %q", res.Log)
	}
	var probe struct {
		Boundaries []int
		Letters    []struct {
			Left, Width int
			C           string
		}
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(res.Log[0], "log: ")), &probe); err != nil {
		t.Fatalf("probe log %q: %v", res.Log[0], err)
	}
	var labels []monthLabel
	var name string
	start, end := 0, 0
	for _, letter := range probe.Letters {
		// The letters of a name abut; names are at least a word space apart.
		if name != "" && letter.Left != end {
			labels = append(labels, monthLabel{name, float64(start+end) / 2})
			name = ""
		}
		if name == "" {
			start = letter.Left
		}
		name += letter.C
		end = letter.Left + letter.Width
	}
	if name != "" {
		labels = append(labels, monthLabel{name, float64(start+end) / 2})
	}
	return probe.Boundaries, labels
}

func TestWeightMonthLabelsSitUnderTheirBands(t *testing.T) {
	sydney := weightLocation(t)
	last := noonUTC(2026, time.December, 20)
	for name, c := range map[string]struct {
		from         time.Time
		months, days int // between readings
	}{
		"daily for 15 months":   {from: last.AddDate(0, -15, 0), days: 1},
		"daily for 25 months":   {from: last.AddDate(0, -25, 0), days: 1},
		"daily for 46 months":   {from: last.AddDate(0, -46, 0), days: 1},
		"monthly for 25 months": {from: noonUTC(2024, time.December, 1), months: 1},
		"monthly for 3 years":   {from: noonUTC(2023, time.December, 1), months: 1},
		"monthly for 10 years":  {from: noonUTC(2016, time.December, 1), months: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var readings []string
			var months []time.Month // of each band
			var previous string
			for at := c.from; !at.After(last); at = at.AddDate(0, c.months, c.days) {
				readings = append(readings, readingAt(at, 80))
				if month := at.In(sydney).Format("2006-01"); month != previous {
					months = append(months, at.In(sydney).Month())
					previous = month
				}
			}
			bands, labels := probeMonthLabels(t, readings)
			if len(bands) != len(months) {
				t.Fatalf("%d month bands, want %d", len(bands), len(months))
			}
			if len(labels) < 6 {
				t.Errorf("%d month labels %v, want at least 6", len(labels), labels)
			}
			for _, label := range labels {
				under := false
				for i, month := range months {
					if label.name != month.String() && label.name != month.String()[:3] {
						continue
					}
					// Only the first and last labels may move off their bands,
					// and only outwards.
					under = under || (i == 0 || label.mid >= float64(bands[i])) &&
						(i == len(months)-1 || label.mid < float64(bands[i+1]))
				}
				if !under {
					t.Errorf("%s, centred at x=%g, is not under its band; bands start at %v", label.name, label.mid, bands)
				}
			}
		})
	}
}

// May and June are clear where they are, though July is not: nudging it
// must not push them along.
func TestWeightClearMonthLabelsStayPut(t *testing.T) {
	last := noonUTC(2026, time.December, 20)
	var readings []string
	for at := last.AddDate(0, -17, 0); !at.After(last.AddDate(0, 0, 22)); at = at.AddDate(0, 0, 1) {
		readings = append(readings, readingAt(at, 80))
	}
	bands, labels := probeMonthLabels(t, readings)
	// Bands run from July 2025, so May 2026 is the eleventh.
	for i, name := range []string{"May", "June"} {
		centre := float64((bands[10+i] + bands[11+i]) / 2)
		if !slices.ContainsFunc(labels, func(l monthLabel) bool {
			return l.name == name && l.mid >= centre && l.mid <= centre+1
		}) {
			t.Errorf("no %s at its usual place x=%g in %v", name, centre, labels)
		}
	}
}

func TestWeightNearbyEndpointValuesKeepTheirLabels(t *testing.T) {
	// 81.0 and 81.1 are both on the 80 to 85 range, at y=354 and y=347. The
	// labels are at opposite ends, so neither has to move.
	res := renderReadings(t, reading(1, 81), reading(20, 81.1))
	wantEndpointLabels(t, res.Image, 354, 347)
}

func TestWeightLastLabelMovesOffTheSeries(t *testing.T) {
	// The series falls through the place above the last point, at y=282.
	res := renderReadings(t, reading(1, 81), reading(20, 79))
	if n := blackPixels(res.Image, image.Rect(726, 284, 760, 300)); n < 10 {
		t.Errorf("%d black pixels below the last point, want the label there", n)
	}
}

func TestWeightLabelsMoveOffGridlines(t *testing.T) {
	// 79.75 is at y=255, so above it the 80 gridline would cross the labels.
	res := renderReadings(t, reading(1, 79.75), reading(8, 79.75), reading(10, 84),
		reading(12, 79.75), reading(20, 79.75))
	for _, x := range []int{72, 726} {
		if n := blackPixels(res.Image, image.Rect(x, 258, x+32, 272)); n < 10 {
			t.Errorf("%d black pixels below the point at x=%d, want the label there", n, x)
		}
		if n := blackPixels(res.Image, image.Rect(x, 238, x+32, 245)); n != 0 {
			t.Errorf("%d black pixels above the gridline at x=%d, want none", n, x)
		}
	}
}

func TestWeightLabelWithoutRoomIsHidden(t *testing.T) {
	// The series swings over the whole range every few pixels under the first
	// label. The two first values are drawn at the same height but read "80.0"
	// and "80.1", so their plots differ only if the label is drawn.
	plot := func(first float64) []byte {
		readings := []string{reading(1, first)}
		for hour := 1; hour <= 60; hour++ {
			at := time.Date(2026, time.December, 1, hour, 0, 0, 0, time.UTC)
			readings = append(readings, readingAt(at, float64(75+10*(hour%2))))
		}
		res := renderReadings(t, append(readings, reading(20, 80))...)
		return res.Image.Pix[res.Image.PixOffset(0, 65):res.Image.PixOffset(0, 425)]
	}
	if !bytes.Equal(plot(80.048), plot(80.052)) {
		t.Error("the first label was drawn across the series")
	}
}

// A unit this long pushes the change into the usual date range.
func TestWeightDateRangeIsAbbreviatedBesideALongChange(t *testing.T) {
	header := func(unit string) *image.RGBA {
		data := fmt.Sprintf(`{"title":"WEIGHT","unit":%q,"readings":[%s,%s]}`,
			unit, reading(1, 81), reading(20, 79))
		dir := writeFiles(t, map[string]string{"input.json": data})
		return renderWeight(t, filepath.Join(dir, "input.json")).Image
	}
	// "December 2026 \u2014 December 2026" ends past x=262, the short form by 240.
	beyond := image.Rect(240, 34, 262, 54)
	if blackPixels(header("KG"), beyond) == 0 {
		t.Fatalf("the full date range does not reach %v", beyond)
	}
	long := header(strings.Repeat("W", 33))
	if n := blackPixels(long, beyond); n != 0 {
		t.Errorf("%d black pixels in %v, want a shorter date range", n, beyond)
	}
	if blackPixels(long, image.Rect(64, 34, 240, 54)) == 0 {
		t.Error("the date range was left out")
	}
}

// tickRows returns the height of each run of ink left of the y axis, in the
// rows of the plot and the numbers beside its ends.
func tickRows(img *image.RGBA) []int {
	var runs []int
	above := false
	for y := 55; y < 436; y++ {
		inked := false
		for x := range 62 {
			inked = inked || img.RGBAAt(x, y) != white
		}
		switch {
		case inked && above:
			runs[len(runs)-1]++
		case inked:
			runs = append(runs, 1)
		}
		above = inked
	}
	return runs
}

func TestWeightCrowdedTickLabelsDoNotOverlap(t *testing.T) {
	// 0 to 1000 in steps of 5 puts gridlines under 2px apart.
	runs := tickRows(renderReadings(t, reading(1, 0), reading(20, 1000)).Image)
	if len(runs) < 6 {
		t.Errorf("%d tick labels, want at least 6", len(runs))
	}
	if slices.Max(runs) > 13 {
		t.Errorf("tick labels overlap: heights %v", runs)
	}
}

func TestWeightLongTickLabelsMoveOffTheAxis(t *testing.T) {
	res := renderReadings(t, reading(1, 995), reading(20, 1000))
	// "1000" at its usual x=30 would cross the axis at x=64.
	for y := 58; y < 71; y++ {
		if got := res.Image.RGBAAt(63, y); got != white && y != 64 {
			t.Errorf("tick label touches the axis at (63,%d)", y)
		}
	}
	if len(tickRows(res.Image)) != 2 {
		t.Errorf("tick rows %v, want 995 and 1000", tickRows(res.Image))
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
		"index.html": `<style>body { margin: 0 } #chart div { position: absolute; line-height: 10px }</style><div id="chart"></div><script>window.renderContext = {generatedAt: 0}; window.data = {readings: [{timestamp: 0, value: 0}, {timestamp: 1, value: 0}]};</script>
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

// weightDiagnostics renders a weight package whose script is expected to throw, and
// returns the diagnostics, including any error of the render itself.
func weightDiagnostics(t *testing.T, dir, dataPath string) string {
	t.Helper()
	res, err := composeAndRender(t, dir, "index.html", decodeDataFile(t, dataPath))
	return fmt.Sprint(res.Log, err)
}

func TestWeightTooFewReadingsThrows(t *testing.T) {
	for name, readings := range map[string][]string{"none": nil, "one": {reading(1, 80)}} {
		t.Run(name, func(t *testing.T) {
			got := weightDiagnostics(t, weightDir, writeReadings(t, readings...))
			want := fmt.Sprintf("Error: chart: need at least two readings, have %d", len(readings))
			if !strings.Contains(got, want) || strings.Contains(got, "error: chart") {
				t.Errorf("diagnostics %q, want an uncaught %q", got, want)
			}
		})
	}
}
