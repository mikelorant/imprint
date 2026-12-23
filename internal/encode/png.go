// Package encode turns a rendered image into the artifact a display accepts.
package encode

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
)

// MIMEPNG is the MIME type of the artifacts PNG produces.
const MIMEPNG = "image/png"

// DisplayPalette is the panel's four shades, light to dark.
var DisplayPalette = [4]color.Gray{{Y: 0xff}, {Y: 0xaa}, {Y: 0x55}, {Y: 0x00}}

// Artifact is an encoded image ready for delivery.
type Artifact struct {
	Bytes []byte
	MIME  string
}

// PNG encodes images as 2-bit indexed PNGs of one exact size, without
// dithering.
type PNG struct {
	Width  int
	Height int
	// Palette holds four different shades. Their order is the order of the PNG
	// palette entries.
	Palette [4]color.Gray
}

// Encode flattens img onto white and writes each pixel as the nearest palette
// shade. An image that is not exactly Width by Height is an error: it is never
// cropped or resized.
func (p PNG) Encode(ctx context.Context, img image.Image) (Artifact, error) {
	if err := ctx.Err(); err != nil {
		return Artifact{}, fmt.Errorf("encode png: %w", err)
	}
	if p.Width <= 0 || p.Height <= 0 {
		return Artifact{}, fmt.Errorf("encode png: size %dx%d is not positive", p.Width, p.Height)
	}
	palette, err := p.colorPalette()
	if err != nil {
		return Artifact{}, fmt.Errorf("encode png: %w", err)
	}
	bounds := img.Bounds()
	if bounds.Dx() != p.Width || bounds.Dy() != p.Height {
		return Artifact{}, fmt.Errorf("encode png: image is %dx%d, want %dx%d",
			bounds.Dx(), bounds.Dy(), p.Width, p.Height)
	}

	flat := image.NewRGBA(bounds)
	draw.Draw(flat, bounds, image.White, image.Point{}, draw.Src)
	draw.Draw(flat, bounds, img, bounds.Min, draw.Over)

	out := image.NewPaletted(bounds, palette)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return Artifact{}, fmt.Errorf("encode png: %w", err)
		}
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			grey := color.GrayModel.Convert(flat.RGBAAt(x, y)).(color.Gray)
			out.SetColorIndex(x, y, p.nearest(grey))
		}
	}

	var data bytes.Buffer
	if err := png.Encode(&data, out); err != nil {
		return Artifact{}, fmt.Errorf("encode png: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Artifact{}, fmt.Errorf("encode png: %w", err)
	}
	return Artifact{Bytes: data.Bytes(), MIME: MIMEPNG}, nil
}

// colorPalette converts Palette for image/png, which writes 2 bits per pixel
// for four entries.
func (p PNG) colorPalette() (color.Palette, error) {
	palette := make(color.Palette, 0, len(p.Palette))
	seen := map[color.Gray]bool{}
	for _, shade := range p.Palette {
		if seen[shade] {
			return nil, fmt.Errorf("palette repeats shade #%02x", shade.Y)
		}
		seen[shade] = true
		palette = append(palette, shade)
	}
	return palette, nil
}

// nearest returns the index of the palette shade closest to grey. The earlier
// entry wins a tie.
func (p PNG) nearest(grey color.Gray) uint8 {
	best, bestDistance := 0, 256
	for i, shade := range p.Palette {
		distance := int(grey.Y) - int(shade.Y)
		if distance < 0 {
			distance = -distance
		}
		if distance < bestDistance {
			best, bestDistance = i, distance
		}
	}
	return uint8(best)
}
