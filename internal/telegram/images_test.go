// images_test.go — tests for Telegram photo saving to the session folder.
package telegram

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func photoFixtureJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 50, B: 20, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode JPEG fixture: %v", err)
	}
	return buf.Bytes()
}

func TestSaveTelegramPhotoSavesLargestOriginal(t *testing.T) {
	fixture := photoFixtureJPEG(t, 2000, 1000)
	client := &mockUpdateClient{
		downloadData:  fixture,
		getFileResult: &TelegramFile{FileID: "large", FileUniqueID: "unique123", FilePath: "photos/large.jpg"},
	}
	photos := []PhotoSize{
		{FileID: "small", FileUniqueID: "smalluniq", Width: 90, Height: 90},
		{FileID: "large", FileUniqueID: "unique123", Width: 2000, Height: 1000},
	}
	sessionFolder := t.TempDir()

	path, err := saveTelegramPhoto(context.Background(), client, sessionFolder, photos)
	if err != nil {
		t.Fatalf("saveTelegramPhoto() error: %v", err)
	}
	want := filepath.Join(sessionFolder, "images", "unique123.jpg")
	if path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	if len(client.getFileCalls) != 1 || client.getFileCalls[0] != "large" {
		t.Fatalf("GetFile calls = %v, want [large]", client.getFileCalls)
	}
	if len(client.downloadPaths) != 1 || client.downloadPaths[0] != "photos/large.jpg" {
		t.Fatalf("Download paths = %v, want [photos/large.jpg]", client.downloadPaths)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved photo: %v", err)
	}
	if !bytes.Equal(data, fixture) {
		t.Fatalf("saved photo bytes differ from fixture (%d vs %d bytes)", len(data), len(fixture))
	}
}

func TestSaveTelegramPhotoEmptyUniqueIDFallsBackToFileID(t *testing.T) {
	fixture := photoFixtureJPEG(t, 100, 50)
	// Mock default GetFileResult has empty FileUniqueID.
	client := &mockUpdateClient{downloadData: fixture}
	photos := []PhotoSize{{FileID: "onlyfile", Width: 100, Height: 50}}
	sessionFolder := t.TempDir()

	path, err := saveTelegramPhoto(context.Background(), client, sessionFolder, photos)
	if err != nil {
		t.Fatalf("saveTelegramPhoto() error: %v", err)
	}
	want := filepath.Join(sessionFolder, "images", "onlyfile.jpg")
	if path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved photo: %v", err)
	}
	if !bytes.Equal(data, fixture) {
		t.Fatalf("saved photo bytes differ from fixture")
	}
}

func TestSaveTelegramPhotoSanitizesName(t *testing.T) {
	client := &mockUpdateClient{
		downloadData:  photoFixtureJPEG(t, 10, 10),
		getFileResult: &TelegramFile{FileID: "x", FileUniqueID: "a/b c.d", FilePath: "photos/x.jpg"},
	}
	photos := []PhotoSize{{FileID: "x", Width: 10, Height: 10}}
	sessionFolder := t.TempDir()

	path, err := saveTelegramPhoto(context.Background(), client, sessionFolder, photos)
	if err != nil {
		t.Fatalf("saveTelegramPhoto() error: %v", err)
	}
	want := filepath.Join(sessionFolder, "images", "a_b_c_d.jpg")
	if path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
}

func TestPickLargestPhotoTiesLast(t *testing.T) {
	got := pickLargestPhoto([]PhotoSize{
		{FileID: "first", Width: 100, Height: 100},
		{FileID: "second", Width: 100, Height: 100},
		{FileID: "small", Width: 10, Height: 10},
	})
	if got.FileID != "second" {
		t.Fatalf("pickLargestPhoto() = %q, want second", got.FileID)
	}
}

func TestSaveTelegramPhotoErrors(t *testing.T) {
	photos := []PhotoSize{{FileID: "x", Width: 10, Height: 10}}
	sessionFolder := t.TempDir()

	getFileErr := errors.New("getfile boom")
	client := &mockUpdateClient{getFileErr: getFileErr}
	if _, err := saveTelegramPhoto(context.Background(), client, sessionFolder, photos); err == nil ||
		!strings.Contains(err.Error(), "cannot download telegram photo") || !errors.Is(err, getFileErr) {
		t.Fatalf("GetFile error = %v, want wrapped cannot download telegram photo", err)
	}

	downloadErr := errors.New("download boom")
	client = &mockUpdateClient{downloadErr: downloadErr}
	if _, err := saveTelegramPhoto(context.Background(), client, sessionFolder, photos); err == nil ||
		!strings.Contains(err.Error(), "cannot download telegram photo") || !errors.Is(err, downloadErr) {
		t.Fatalf("Download error = %v, want wrapped cannot download telegram photo", err)
	}
}

func TestBotClientDownload(t *testing.T) {
	t.Run("200 returns bytes", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("file-bytes"))
		}))
		defer server.Close()
		client := &BotClient{fileBaseURL: server.URL, httpClient: server.Client()}
		data, err := client.Download(context.Background(), "/photos/x.jpg")
		if err != nil {
			t.Fatalf("Download() error: %v", err)
		}
		if string(data) != "file-bytes" {
			t.Fatalf("data = %q, want file-bytes", data)
		}
	})

	t.Run("over cap", func(t *testing.T) {
		body := bytes.Repeat([]byte("a"), maxTelegramFileSize+1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(body)
		}))
		defer server.Close()
		client := &BotClient{fileBaseURL: server.URL, httpClient: server.Client()}
		_, err := client.Download(context.Background(), "photos/big.jpg")
		if err == nil || err.Error() != "telegram file too large: exceeds 20 MB limit" {
			t.Fatalf("Download() error = %v, want exact too-large error", err)
		}
	})

	t.Run("non-200", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("oops"))
		}))
		defer server.Close()
		client := &BotClient{fileBaseURL: server.URL, httpClient: server.Client()}
		_, err := client.Download(context.Background(), "photos/x.jpg")
		want := "telegram file download returned status 500: oops"
		if err == nil || err.Error() != want {
			t.Fatalf("Download() error = %v, want %q", err, want)
		}
	})
}
