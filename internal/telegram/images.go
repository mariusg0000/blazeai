// images.go — Telegram photo intake: saves the downloaded original bytes
// into the session folder so the model can load the path via read_file.
// Layer: transport intake. Dependencies: stdlib only.
package telegram

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// pickLargestPhoto returns the variant with the largest Width*Height; ties go to the last.
func pickLargestPhoto(photos []PhotoSize) PhotoSize {
	largest := PhotoSize{}
	largestArea := -1
	for _, photo := range photos {
		area := photo.Width * photo.Height
		if area >= largestArea {
			largest = photo
			largestArea = area
		}
	}
	return largest
}

// saveTelegramPhoto downloads the largest photo variant and saves the
// original bytes under <sessionFolder>/images/, returning the saved path.
// No resizing here; read_file resizes on load.
func saveTelegramPhoto(ctx context.Context, client telegramClient, sessionFolder string, photos []PhotoSize) (string, error) {
	photo := pickLargestPhoto(photos)
	file, err := client.GetFile(ctx, photo.FileID)
	if err != nil {
		return "", fmt.Errorf("cannot download telegram photo: %w", err)
	}
	data, err := client.Download(ctx, file.FilePath)
	if err != nil {
		return "", fmt.Errorf("cannot download telegram photo: %w", err)
	}
	name := file.FileUniqueID
	if name == "" {
		name = photo.FileID
	}
	name = sanitizePhotoName(name)
	if name == "" {
		name = fmt.Sprintf("photo_%dx%d", photo.Width, photo.Height)
	}
	dest := filepath.Join(sessionFolder, "images", name+".jpg")
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return "", fmt.Errorf("cannot save telegram photo: %w", err)
	}
	if err := os.WriteFile(dest, data, 0644); err != nil {
		return "", fmt.Errorf("cannot save telegram photo: %w", err)
	}
	return dest, nil
}

func sanitizePhotoName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}
