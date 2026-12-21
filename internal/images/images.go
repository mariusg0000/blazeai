// images.go — bounded JPEG resizing for image input.
// Converts arbitrary uploaded images (JPEG/PNG/GIF) into bounded JPEG data
// for provider-neutral image_url parts.
// Layer: media processing. Dependencies: stdlib image decoders, golang.org/x/image/draw.
package images

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"

	"golang.org/x/image/draw"
)

const (
	maxImageBytes  = 32 << 20
	maxImagePixels = 50_000_000
)

// ResizeToJPEG decodes an image, downscales it so its longest side fits
// maxLong (never upscaling), and always re-encodes as JPEG quality 80.
//
// WHAT:  Normalizes arbitrary JPEG/PNG/GIF bytes to bounded JPEG.
// HOW:   Rejects data over maxImageBytes and images declaring over
// maxImagePixels pixels (via DecodeConfig) before full decode, then
// longest-side proportional scaling, rounded to nearest (min 1),
// CatmullRom. Transparency is flattened onto an opaque white
// background in place (scaled dst or decoded img), with no full-size
// copy. GIF decodes first frame only (image.Decode) and EXIF
// orientation is not applied.
// RETURNS: JPEG bytes; error if maxLong < 1, data or declared pixels exceed
// the limits, or decoding fails.
func ResizeToJPEG(data []byte, maxLong int) ([]byte, error) {
	if maxLong < 1 {
		return nil, errors.New("max image long size must be at least 1")
	}
	if len(data) > maxImageBytes {
		return nil, fmt.Errorf("image data too large (%d bytes > %d bytes limit)", len(data), maxImageBytes)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("cannot decode image: %w", err)
	}
	if pixels := int64(cfg.Width) * int64(cfg.Height); pixels > maxImagePixels {
		return nil, fmt.Errorf("image dimensions %dx%d too large (%d pixels > %d pixels limit)", cfg.Width, cfg.Height, pixels, maxImagePixels)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("cannot decode image: %w", err)
	}
	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()

	var result image.Image
	if longest := max(width, height); longest > maxLong {
		scale := float64(maxLong) / float64(longest)
		newWidth := max(1, int(math.Round(float64(width)*scale)))
		newHeight := max(1, int(math.Round(float64(height)*scale)))
		dst := image.NewRGBA(image.Rect(0, 0, newWidth, newHeight))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, bounds, draw.Src, nil)
		// RGBA is premultiplied; flatten onto white in place: dst stores
		// c*a/255, so over white c' = c*a/255 + (255-a).
		for i := 0; i+3 < len(dst.Pix); i += 4 {
			a := dst.Pix[i+3]
			if a == 255 {
				continue
			}
			if a == 0 {
				dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2] = 255, 255, 255
			} else {
				for c := range 3 {
					v := int(dst.Pix[i+c]) + 255 - int(a)
					if v > 255 {
						v = 255
					}
					dst.Pix[i+c] = uint8(v)
				}
			}
			dst.Pix[i+3] = 255
		}
		result = dst
	} else if opaque, ok := img.(interface{ Opaque() bool }); ok && !opaque.Opaque() {
		// Flatten decoded img in place; RGBA() returns premultiplied
		// 16-bit values, so adding 0xffff-a composites over white.
		if setter, ok := img.(interface {
			Set(x, y int, c color.Color)
		}); ok {
			for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
				for x := bounds.Min.X; x < bounds.Max.X; x++ {
					r, g, b, a := img.At(x, y).RGBA()
					if a == 0xffff {
						continue
					}
					white := 0xffff - a
					setter.Set(x, y, color.RGBA64{R: uint16(min(r+white, 0xffff)), G: uint16(min(g+white, 0xffff)), B: uint16(min(b+white, 0xffff)), A: 0xffff})
				}
			}
			result = img
		} else {
			flattened := image.NewRGBA(bounds)
			draw.Draw(flattened, bounds, &image.Uniform{color.White}, image.Point{}, draw.Src)
			draw.Draw(flattened, bounds, img, bounds.Min, draw.Over)
			result = flattened
		}
	} else {
		result = img
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, result, &jpeg.Options{Quality: 80}); err != nil {
		return nil, fmt.Errorf("cannot encode image as JPEG: %w", err)
	}
	return buf.Bytes(), nil
}

// DataURI returns a base64 JPEG data URI for embedding in image_url parts.
func DataURI(jpegData []byte) string {
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpegData)
}
