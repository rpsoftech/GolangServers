package utility_functions

import (
	"strings"
	"testing"
)

func TestGetMime(t *testing.T) {
	cases := map[string]string{
		"photo.jpg":       "image/jpeg",
		"PHOTO.JPG":       "image/jpeg",
		"Bill.Pdf":        "application/pdf",
		"clip.final.MP4":  "video/mp4",
		"data.unknownext": "application/octet-stream",
		"README":          "application/octet-stream",
		"name.":           "application/octet-stream",
		"":                "application/octet-stream",
	}
	for name, want := range cases {
		if got := GetMime(name); got != want {
			t.Errorf("GetMime(%q) = %q, want %q", name, got, want)
		}
	}
}

// GetMime looks up lower case, so a key with upper case could never be found.
func TestMimeListKeysAreLowerCase(t *testing.T) {
	for ext := range mimeList {
		if ext != strings.ToLower(ext) {
			t.Errorf("key %q is not lower case", ext)
		}
	}
}
