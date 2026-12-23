package main

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
)

// displayPalette is the panel's four shades. Four entries make image/png write
// 2 bits per pixel.
var displayPalette = color.Palette{
	color.Gray{Y: 0xff}, color.Gray{Y: 0xaa}, color.Gray{Y: 0x55}, color.Gray{Y: 0x00},
}

// encodePNG flattens img onto white and writes each pixel as the nearest
// display shade, without dithering.
func encodePNG(img image.Image) ([]byte, error) {
	bounds := img.Bounds()
	flat := image.NewRGBA(bounds)
	draw.Draw(flat, bounds, image.White, image.Point{}, draw.Src)
	draw.Draw(flat, bounds, img, bounds.Min, draw.Over)

	out := image.NewPaletted(bounds, displayPalette)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			grey := int(color.GrayModel.Convert(flat.RGBAAt(x, y)).(color.Gray).Y)
			// The shades are 85 apart, and the palette runs light to dark.
			out.SetColorIndex(x, y, uint8(3-(grey+42)/85))
		}
	}

	var data bytes.Buffer
	if err := png.Encode(&data, out); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}
