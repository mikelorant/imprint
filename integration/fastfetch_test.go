package integration

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mikelorant/imprint/internal/pipeline"
)

const (
	fastfetchDir     = "../examples/fastfetch"
	fastfetchFixture = "fixtures/sample.json"
)

func TestFastfetchValidate(t *testing.T) {
	if err := pipeline.Validate(context.Background(), fastfetchDir); err != nil {
		t.Fatalf("validate examples/fastfetch: %v", err)
	}
}

func TestFastfetchTransform(t *testing.T) {
	t.Run("sample fixture", func(t *testing.T) {
		got, err := pipeline.Transform(context.Background(), pipeline.Options{
			PackageDir:  fastfetchDir,
			FixturePath: fastfetchFixture,
		})
		if err != nil {
			t.Fatalf("transform sample fixture: %v", err)
		}
		m, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("transform returned %T, want map[string]any", got)
		}
		checks := map[string]string{
			"title":   "demo@workstation-01",
			"os":      "ExampleOS 15.0 (Horizon)",
			"host":    "ExampleBox Pro (Model X1)",
			"kernel":  "ExampleKernel 6.12.0 (arm64)",
			"uptime":  "3d 14h 22m",
			"shell":   "zsh 5.9",
			"cpu":     "Example Silicon E2 (12 cores)",
			"gpu":     "Example Graphics 16 (16 cores)",
			"display": "2560x1440 @ 60 Hz",
			"battery": "84% (Discharging)",
		}
		for key, want := range checks {
			if val, _ := m[key].(string); val != want {
				t.Errorf("%s = %q, want %q", key, val, want)
			}
		}
		mem, _ := m["memory"].(map[string]any)
		if mem == nil || mem["label"] != "12.4 / 32.0 GiB (39%)" {
			t.Errorf("memory = %#v, want label 12.4 / 32.0 GiB (39%%)", mem)
		}
		disk, _ := m["disk"].(map[string]any)
		if disk == nil || disk["label"] != "250.0 / 500.0 GiB (50%)" {
			t.Errorf("disk = %#v, want label 250.0 / 500.0 GiB (50%%)", disk)
		}
	})

	t.Run("skips errored modules", func(t *testing.T) {
		pkg := t.TempDir()
		if err := os.CopyFS(pkg, os.DirFS(fastfetchDir)); err != nil {
			t.Fatal(err)
		}
		input := `[
			{"type":"OS","error":"failed to detect OS","result":{"prettyName":"ShouldSkip"}},
			{"type":"Host","result":{"name":"FallbackBox"}},
			{"type":"Battery","error":"no battery"},
			{"type":"Kernel","result":null}
		]`
		fixture := filepath.Join(pkg, "fixtures", "errors.json")
		if err := os.WriteFile(fixture, []byte(input), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := pipeline.Transform(context.Background(), pipeline.Options{
			PackageDir:  pkg,
			FixturePath: "fixtures/errors.json",
		})
		if err != nil {
			t.Fatalf("transform with errored modules: %v", err)
		}
		m, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("transform returned %T, want map[string]any", got)
		}
		if m["title"] != "FallbackBox" {
			t.Errorf("title = %#v, want FallbackBox", m["title"])
		}
		for _, skipped := range []string{"os", "battery", "kernel"} {
			if m[skipped] != nil {
				t.Errorf("%s = %#v, want nil", skipped, m[skipped])
			}
		}
	})

	t.Run("non-array input fails", func(t *testing.T) {
		pkg := t.TempDir()
		if err := os.CopyFS(pkg, os.DirFS(fastfetchDir)); err != nil {
			t.Fatal(err)
		}
		fixture := filepath.Join(pkg, "fixtures", "bad.json")
		if err := os.WriteFile(fixture, []byte(`{"type":"OS"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := pipeline.Transform(context.Background(), pipeline.Options{
			PackageDir:  pkg,
			FixturePath: "fixtures/bad.json",
		})
		if err == nil {
			t.Fatal("transform succeeded on object input, want error")
		}
		if !strings.Contains(err.Error(), "array") {
			t.Errorf("error = %q, want mention of array", err.Error())
		}
	})
}

func TestFastfetchPreview(t *testing.T) {
	artifact, err := pipeline.Render(context.Background(), pipeline.Options{
		PackageDir:  fastfetchDir,
		FixturePath: fastfetchFixture,
	})
	if err != nil {
		t.Fatalf("render examples/fastfetch: %v", err)
	}
	data := artifact.Bytes

	if string(data[12:16]) != "IHDR" {
		t.Fatalf("first chunk is %q", data[12:16])
	}
	width, height := binary.BigEndian.Uint32(data[16:20]), binary.BigEndian.Uint32(data[20:24])
	if width != 800 || height != 480 || data[24] != 2 || data[25] != 3 {
		t.Errorf("IHDR = %dx%d, bit depth %d, colour type %d; want 800x480, 2, 3",
			width, height, data[24], data[25])
	}

	img := decodePaletted(t, data)
	var gotPalette []string
	for _, c := range img.Palette {
		r, g, b, a := c.RGBA()
		gotPalette = append(gotPalette, fmt.Sprintf("%02x%02x%02x%02x", r>>8, g>>8, b>>8, a>>8))
	}
	wantPalette := []string{"ffffffff", "aaaaaaff", "555555ff", "000000ff"}
	if !slices.Equal(gotPalette, wantPalette) {
		t.Errorf("palette = %q, want %q", gotPalette, wantPalette)
	}

	// Verify content was actually drawn (not a blank canvas).
	ink := 0
	for _, idx := range img.Pix {
		if idx != indexWhite {
			ink++
		}
	}
	if ink < 1000 {
		t.Errorf("only %d non-white pixels rendered, want visible layout", ink)
	}
}

func TestFastfetchExecWithStub(t *testing.T) {
	sample, err := os.ReadFile(filepath.Join(fastfetchDir, fastfetchFixture))
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	samplePath := filepath.Join(binDir, "sample.json")
	if err := os.WriteFile(samplePath, sample, 0o644); err != nil {
		t.Fatal(err)
	}
	stubPath := filepath.Join(binDir, "fastfetch")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" != \"--format\" ] || [ \"$2\" != \"json\" ]; then\n" +
		"  echo \"unexpected args: $*\" >&2\n" +
		"  exit 2\n" +
		"fi\n" +
		"cat " + samplePath + "\n"
	if err := os.WriteFile(stubPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	got, err := pipeline.Fetch(context.Background(), pipeline.Options{
		PackageDir: fastfetchDir,
	})
	if err != nil {
		t.Fatalf("fetch via stub fastfetch: %v", err)
	}
	if !bytes.Equal(got, sample) {
		t.Errorf("fetched %d bytes differ from fixture (%d bytes)", len(got), len(sample))
	}
}
