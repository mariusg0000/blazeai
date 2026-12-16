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
	_ "image/gif"
	"image/jpeg"
	_ "image/jpeg"
	_ "image/png"
	"math"

	"golang.org/x/image/draw"
)

// ResizeToJPEG decodes an image, downscales it so its longest side fits
// maxLong (never upscaling), and always re-encodes as JPEG quality 80.
//
// WHAT:  Normalizes arbitrary JPEG/PNG/GIF bytes to bounded JPEG.
// HOW:   Longest-side proportional scaling, rounded to nearest (min 1), CatmullRom.
// RETURNS: JPEG bytes; error if maxLong < 1 or decoding fails.
func ResizeToJPEG(data []byte, maxLong int) ([]byte, error) {
	if maxLong < 1 {
		return nil, errors.New("max image long size must be at least 1")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("cannot decode image: %w", err)
	}
	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()

	result := img
	if longest := max(width, height); longest > maxLong {
		scale := float64(maxLong) / float64(longest)
		newWidth := max(1, int(math.Round(float64(width)*scale)))
		newHeight := max(1, int(math.Round(float64(height)*scale)))
		dst := image.NewRGBA(image.Rect(0, 0, newWidth, newHeight))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, bounds, draw.Src, nil)
		result = dst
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
