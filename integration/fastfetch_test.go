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
	fastfetchFixture = "fixtures/sample.txt"
)

func TestFastfetchValidate(t *testing.T) {
	if err := pipeline.Validate(context.Background(), fastfetchDir); err != nil {
		t.Fatalf("validate examples/fastfetch: %v", err)
	}
}

func TestFastfetchTransform(t *testing.T) {
	t.Run("sample fixture passes through unchanged", func(t *testing.T) {
		want, err := os.ReadFile(filepath.Join(fastfetchDir, fastfetchFixture))
		if err != nil {
			t.Fatal(err)
		}
		got, err := pipeline.Transform(context.Background(), pipeline.Options{
			PackageDir:  fastfetchDir,
			FixturePath: fastfetchFixture,
		})
		if err != nil {
			t.Fatalf("transform sample fixture: %v", err)
		}
		text, ok := got.(string)
		if !ok {
			t.Fatalf("transform returned %T, want string", got)
		}
		if text != string(want) {
			t.Errorf("transform output differs from fixture:\ngot:\n%s\nwant:\n%s", text, string(want))
		}
	})

	t.Run("invalid utf-8 fails cleanly", func(t *testing.T) {
		pkg := t.TempDir()
		if err := os.CopyFS(pkg, os.DirFS(fastfetchDir)); err != nil {
			t.Fatal(err)
		}
		fixture := filepath.Join(pkg, "fixtures", "invalid.txt")
		if err := os.WriteFile(fixture, []byte{0xff, 0xfe, 0x00, 'a'}, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := pipeline.Transform(context.Background(), pipeline.Options{
			PackageDir:  pkg,
			FixturePath: "fixtures/invalid.txt",
		})
		if err == nil {
			t.Fatal("transform succeeded on invalid UTF-8, want error")
		}
		if !strings.Contains(err.Error(), "UTF-8") {
			t.Errorf("error = %q, want mention of UTF-8", err.Error())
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
	samplePath := filepath.Join(binDir, "sample.txt")
	if err := os.WriteFile(samplePath, sample, 0o644); err != nil {
		t.Fatal(err)
	}
	stubPath := filepath.Join(binDir, "fastfetch")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" != \"--pipe\" ]; then\n" +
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
