package encode

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"slices"
	"strings"
	"testing"
)

func encodeDecode(t *testing.T, enc PNG, img image.Image) (Artifact, *image.Paletted) {
	t.Helper()
	artifact, err := enc.Encode(context.Background(), img)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return artifact, decodePaletted(t, artifact.Bytes)
}

func decodePaletted(t *testing.T, data []byte) *image.Paletted {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	paletted, ok := img.(*image.Paletted)
	if !ok {
		t.Fatalf("decoded %T, want *image.Paletted", img)
	}
	return paletted
}

func TestPNGEncodeWritesIHDR(t *testing.T) {
	enc := PNG{Width: 800, Height: 480, Palette: DisplayPalette}
	artifact, _ := encodeDecode(t, enc, image.NewRGBA(image.Rect(0, 0, 800, 480)))

	if artifact.MIME != "image/png" {
		t.Errorf("MIME = %q, want image/png", artifact.MIME)
	}
	data := artifact.Bytes
	if len(data) < 26 || string(data[12:16]) != "IHDR" {
		t.Fatalf("no IHDR chunk in %d bytes", len(data))
	}
	width, height := binary.BigEndian.Uint32(data[16:20]), binary.BigEndian.Uint32(data[20:24])
	if width != 800 || height != 480 {
		t.Errorf("size = %dx%d, want 800x480", width, height)
	}
	if data[24] != 2 {
		t.Errorf("bit depth = %d, want 2", data[24])
	}
	if data[25] != 3 {
		t.Errorf("colour type = %d, want 3 (indexed)", data[25])
	}
}

func TestPNGEncodeWritesPalette(t *testing.T) {
	enc := PNG{Width: 1, Height: 1, Palette: DisplayPalette}
	_, img := encodeDecode(t, enc, image.NewGray(image.Rect(0, 0, 1, 1)))

	var got []uint8
	for _, entry := range img.Palette {
		r, g, b, a := entry.RGBA()
		if r != g || g != b || a != 0xffff {
			t.Errorf("palette entry %v is not an opaque grey", entry)
		}
		got = append(got, uint8(r>>8))
	}
	if want := []uint8{0xff, 0xaa, 0x55, 0x00}; !slices.Equal(got, want) {
		t.Errorf("palette = %v, want %v", got, want)
	}
}

func TestPNGEncodeThresholds(t *testing.T) {
	tests := []struct {
		grey, want uint8
	}{
		{0, 0x00}, {42, 0x00}, {43, 0x55}, {85, 0x55}, {127, 0x55},
		{128, 0xaa}, {170, 0xaa}, {212, 0xaa}, {213, 0xff}, {255, 0xff},
	}
	// A non-zero origin checks that pixels are read from the image's bounds.
	src := image.NewGray(image.Rect(5, 7, 5+len(tests), 8))
	for i, tt := range tests {
		src.SetGray(5+i, 7, color.Gray{Y: tt.grey})
	}
	enc := PNG{Width: len(tests), Height: 1, Palette: DisplayPalette}
	_, img := encodeDecode(t, enc, src)

	for i, tt := range tests {
		if got := color.GrayModel.Convert(img.At(i, 0)).(color.Gray).Y; got != tt.want {
			t.Errorf("grey %d became %d, want %d", tt.grey, got, tt.want)
		}
	}
}

func TestPNGEncodeFlattensOntoWhite(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	src.SetNRGBA(1, 0, color.NRGBA{A: 0x55}) // one third black over white
	enc := PNG{Width: 2, Height: 1, Palette: DisplayPalette}
	_, img := encodeDecode(t, enc, src)

	for x, want := range []uint8{0xff, 0xaa} {
		if got := color.GrayModel.Convert(img.At(x, 0)).(color.Gray).Y; got != want {
			t.Errorf("pixel %d = %d, want %d", x, got, want)
		}
	}
}

func TestPNGEncodeRejectsBadInput(t *testing.T) {
	valid := PNG{Width: 8, Height: 4, Palette: DisplayPalette}
	repeated := valid
	repeated.Palette[1] = repeated.Palette[0]
	tests := []struct {
		name   string
		enc    PNG
		bounds image.Rectangle
		want   string
	}{
		{"extra height", valid, image.Rect(0, 0, 8, 5), "image is 8x5, want 8x4"},
		{"short height", valid, image.Rect(0, 0, 8, 3), "image is 8x3, want 8x4"},
		{"extra width", valid, image.Rect(0, 0, 9, 4), "image is 9x4, want 8x4"},
		{"short width", valid, image.Rect(0, 0, 7, 4), "image is 7x4, want 8x4"},
		{"unset size", PNG{Palette: DisplayPalette}, image.Rect(0, 0, 0, 0), "not positive"},
		{"unset palette", PNG{Width: 8, Height: 4}, image.Rect(0, 0, 8, 4), "repeats shade"},
		{"repeated shade", repeated, image.Rect(0, 0, 8, 4), "repeats shade #ff"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			artifact, err := tt.enc.Encode(context.Background(), image.NewRGBA(tt.bounds))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one containing %q", err, tt.want)
			}
			if artifact.Bytes != nil {
				t.Errorf("got %d bytes with an error", len(artifact.Bytes))
			}
		})
	}
}

func TestPNGEncodeHonoursContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	enc := PNG{Width: 1, Height: 1, Palette: DisplayPalette}
	if _, err := enc.Encode(ctx, image.NewGray(image.Rect(0, 0, 1, 1))); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
}

func TestPNGEncodeKeepsWeightGoldenPixels(t *testing.T) {
	data, err := os.ReadFile("../../examples/weight/fixtures/expected.png")
	if err != nil {
		t.Fatal(err)
	}
	golden := decodePaletted(t, data)
	enc := PNG{Width: 800, Height: 480, Palette: DisplayPalette}
	_, got := encodeDecode(t, enc, golden)

	if got.Bounds() != golden.Bounds() {
		t.Fatalf("bounds = %v, want %v", got.Bounds(), golden.Bounds())
	}
	for y := range 480 {
		for x := range 800 {
			gr, gg, gb, ga := got.At(x, y).RGBA()
			wr, wg, wb, wa := golden.At(x, y).RGBA()
			if gr != wr || gg != wg || gb != wb || ga != wa {
				t.Fatalf("pixel (%d, %d) = %v, want %v", x, y, got.At(x, y), golden.At(x, y))
			}
		}
	}
}
