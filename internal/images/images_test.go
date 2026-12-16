// images_test.go — tests for bounded JPEG resizing and data URIs.
package images

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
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
