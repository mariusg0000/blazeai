// images_test.go — tests for bounded JPEG resizing and data URIs.
package images

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

func solidImage(width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 50, B: 20, A: 255})
		}
	}
	return img
}

func encodeJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, solidImage(width, height), nil); err != nil {
		t.Fatalf("encode JPEG fixture: %v", err)
	}
	return buf.Bytes()
}

func decodeDims(t *testing.T, data []byte) (int, int, string) {
	t.Helper()
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode output config: %v", err)
	}
	return cfg.Width, cfg.Height, format
}

func TestResizeToJPEGBoundsLongestSide(t *testing.T) {
	out, err := ResizeToJPEG(encodeJPEG(t, 2000, 1000), 1024)
	if err != nil {
		t.Fatalf("ResizeToJPEG() error: %v", err)
	}
	if len(out) < 2 || out[0] != 0xFF || out[1] != 0xD8 {
		t.Fatalf("output missing JPEG magic bytes: %x", out[:min(2, len(out))])
	}
	w, h, format := decodeDims(t, out)
	if format != "jpeg" || w != 1024 || h != 512 {
		t.Fatalf("resized = %s %dx%d, want jpeg 1024x512", format, w, h)
	}
}

func TestResizeToJPEGNoUpscale(t *testing.T) {
	out, err := ResizeToJPEG(encodeJPEG(t, 100, 50), 1024)
	if err != nil {
		t.Fatalf("ResizeToJPEG() error: %v", err)
	}
	w, h, format := decodeDims(t, out)
	if format != "jpeg" || w != 100 || h != 50 {
		t.Fatalf("resized = %s %dx%d, want jpeg 100x50", format, w, h)
	}
}

func TestResizeToJPEGFromPNG(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, solidImage(2000, 1000)); err != nil {
		t.Fatalf("encode PNG fixture: %v", err)
	}
	out, err := ResizeToJPEG(buf.Bytes(), 1024)
	if err != nil {
		t.Fatalf("ResizeToJPEG(PNG) error: %v", err)
	}
	if len(out) < 2 || out[0] != 0xFF || out[1] != 0xD8 {
		t.Fatalf("PNG input did not produce JPEG magic bytes")
	}
	w, h, format := decodeDims(t, out)
	if format != "jpeg" || w != 1024 || h != 512 {
		t.Fatalf("resized = %s %dx%d, want jpeg 1024x512", format, w, h)
	}
}

func decodeFirstPixel(t *testing.T, data []byte) (uint32, uint32, uint32) {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode output JPEG: %v", err)
	}
	r, g, b, _ := img.At(0, 0).RGBA()
	return r >> 8, g >> 8, b >> 8
}

func TestResizeToJPEGTransparentFlattenedOntoWhite(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 0, B: 0, A: 0})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode transparent PNG: %v", err)
	}
	out, err := ResizeToJPEG(buf.Bytes(), 1024)
	if err != nil {
		t.Fatalf("ResizeToJPEG(transparent) error: %v", err)
	}
	r, g, b := decodeFirstPixel(t, out)
	if r < 240 || g < 240 || b < 240 {
		t.Fatalf("transparent pixel flattened = (%d,%d,%d), want near-white", r, g, b)
	}
}

func TestResizeToJPEGTransparentScaledOntoWhite(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 0, B: 0, A: 0})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode transparent PNG: %v", err)
	}
	out, err := ResizeToJPEG(buf.Bytes(), 4)
	if err != nil {
		t.Fatalf("ResizeToJPEG(transparent scaled) error: %v", err)
	}
	w, h, format := decodeDims(t, out)
	if format != "jpeg" || w != 4 || h != 4 {
		t.Fatalf("scaled = %s %dx%d, want jpeg 4x4", format, w, h)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode output JPEG: %v", err)
	}
	for _, pt := range []image.Point{{0, 0}, {3, 0}, {0, 3}, {3, 3}} {
		r, g, b, _ := decoded.At(pt.X, pt.Y).RGBA()
		if r>>8 < 240 || g>>8 < 240 || b>>8 < 240 {
			t.Fatalf("scaled transparent corner %v = (%d,%d,%d), want near-white", pt, r>>8, g>>8, b>>8)
		}
	}
}

func TestResizeToJPEGSemiTransparentFlattenedOntoWhite(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 0, B: 0, A: 128})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode semi-transparent PNG: %v", err)
	}
	out, err := ResizeToJPEG(buf.Bytes(), 1024)
	if err != nil {
		t.Fatalf("ResizeToJPEG(semi-transparent) error: %v", err)
	}
	r, g, b := decodeFirstPixel(t, out)
	// Over white: (255,128,128) premultiplied-composited gives (255,127,127).
	want := []uint32{255, 127, 127}
	for c, got := range []uint32{r, g, b} {
		diff := int(got) - int(want[c])
		if diff < -12 || diff > 12 {
			t.Fatalf("semi-transparent pixel = (%d,%d,%d), want channel %d near %d", r, g, b, c, want[c])
		}
	}
}

func TestResizeToJPEGOpaquePixelPreserved(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, solidImage(8, 8)); err != nil {
		t.Fatalf("encode opaque PNG: %v", err)
	}
	out, err := ResizeToJPEG(buf.Bytes(), 1024)
	if err != nil {
		t.Fatalf("ResizeToJPEG(opaque) error: %v", err)
	}
	r, g, b := decodeFirstPixel(t, out)
	if diff := int(r) - 200; diff < -6 || diff > 6 {
		t.Fatalf("opaque pixel R = %d, want near 200", r)
	}
	if diff := int(g) - 50; diff < -6 || diff > 6 {
		t.Fatalf("opaque pixel G = %d, want near 50", g)
	}
	if diff := int(b) - 20; diff < -6 || diff > 6 {
		t.Fatalf("opaque pixel B = %d, want near 20", b)
	}
}

func TestResizeToJPEGAnimatedGIFFirstFrame(t *testing.T) {
	palette := color.Palette{color.RGBA{R: 255, A: 255}, color.RGBA{B: 255, A: 255}}
	frame := func(idx uint8) *image.Paletted {
		img := image.NewPaletted(image.Rect(0, 0, 8, 8), palette)
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				img.SetColorIndex(x, y, idx)
			}
		}
		return img
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{frame(0), frame(1)}, Delay: []int{0, 0}}); err != nil {
		t.Fatalf("encode animated GIF: %v", err)
	}
	out, err := ResizeToJPEG(buf.Bytes(), 1024)
	if err != nil {
		t.Fatalf("ResizeToJPEG(GIF) error: %v", err)
	}
	r, g, b := decodeFirstPixel(t, out)
	if r < 200 || g > 55 || b > 55 {
		t.Fatalf("GIF pixel = (%d,%d,%d), want first-frame red near (255,0,0)", r, g, b)
	}
}

// pngIHDR builds a header-only PNG (signature + IHDR, no pixel data)
// declaring width x height, so DecodeConfig succeeds without allocating
// the declared image.
func pngIHDR(width, height uint32) []byte {
	ihdr := make([]byte, 0, 17)
	ihdr = append(ihdr, "IHDR"...)
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], width)
	ihdr = append(ihdr, b[:]...)
	binary.BigEndian.PutUint32(b[:], height)
	ihdr = append(ihdr, b[:]...)
	ihdr = append(ihdr, 8, 2, 0, 0, 0)
	out := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	binary.BigEndian.PutUint32(b[:], 13)
	out = append(out, b[:]...)
	out = append(out, ihdr...)
	binary.BigEndian.PutUint32(b[:], crc32.ChecksumIEEE(ihdr))
	out = append(out, b[:]...)
	return out
}

func encodePNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, solidImage(width, height)); err != nil {
		t.Fatalf("encode PNG fixture: %v", err)
	}
	return buf.Bytes()
}

func TestResizeToJPEGRejectsOversizedData(t *testing.T) {
	_, err := ResizeToJPEG(make([]byte, maxImageBytes+1), 1024)
	want := "image data too large (33554433 bytes > 33554432 bytes limit)"
	if err == nil || err.Error() != want {
		t.Fatalf("oversized data error = %v, want exact %q", err, want)
	}
}

func TestResizeToJPEGPixelLimit(t *testing.T) {
	_, err := ResizeToJPEG(pngIHDR(10000, 10000), 1024)
	want := "image dimensions 10000x10000 too large (100000000 pixels > 50000000 pixels limit)"
	if err == nil || err.Error() != want {
		t.Fatalf("pixel limit error = %v, want exact %q", err, want)
	}
}

func TestResizeToJPEGTinyPNG(t *testing.T) {
	out, err := ResizeToJPEG(encodePNG(t, 8, 6), 1024)
	if err != nil {
		t.Fatalf("ResizeToJPEG(tiny PNG) error: %v", err)
	}
	w, h, format := decodeDims(t, out)
	if format != "jpeg" || w != 8 || h != 6 {
		t.Fatalf("tiny PNG resized = %s %dx%d, want jpeg 8x6", format, w, h)
	}
}

func TestResizeToJPEGTruncatedHeader(t *testing.T) {
	cases := map[string][]byte{
		"empty":           {},
		"truncated PNG":   encodePNG(t, 8, 6)[:16],
		"truncated magic": encodePNG(t, 8, 6)[:4],
	}
	for name, data := range cases {
		if _, err := ResizeToJPEG(data, 1024); err == nil || !strings.Contains(err.Error(), "cannot decode image") {
			t.Fatalf("%s error = %v, want containing %q", name, err, "cannot decode image")
		}
	}
}

func TestResizeToJPEGErrors(t *testing.T) {
	if _, err := ResizeToJPEG([]byte("not an image"), 1024); err == nil || !strings.Contains(err.Error(), "cannot decode image") {
		t.Fatalf("garbage error = %v, want containing %q", err, "cannot decode image")
	}
	if _, err := ResizeToJPEG(encodeJPEG(t, 10, 10), 0); err == nil || err.Error() != "max image long size must be at least 1" {
		t.Fatalf("maxLong=0 error = %v, want exact %q", err, "max image long size must be at least 1")
	}
}

func TestDataURI(t *testing.T) {
	data := []byte{0xFF, 0xD8, 0xFF, 0xD9}
	got := DataURI(data)
	want := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(data)
	if got != want {
		t.Fatalf("DataURI() = %q, want %q", got, want)
	}
	if !strings.HasPrefix(got, "data:image/jpeg;base64,") {
		t.Fatalf("DataURI() %q missing prefix", got)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(got, "data:image/jpeg;base64,"))
	if err != nil || !bytes.Equal(decoded, data) {
		t.Fatalf("DataURI payload round-trip = %x, %v, want %x", decoded, err, data)
	}
}
