package whatsapp_core

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

func testJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// countGenerators replaces the thumbnail generators with fakes and returns the
// names of the ones that were called.
func countGenerators(t *testing.T) *[]string {
	t.Helper()
	oldImage, oldVideo, oldPDF := generateImageThumbnail, generateVideoThumbnail, generatePDFThumbnail
	t.Cleanup(func() {
		generateImageThumbnail, generateVideoThumbnail, generatePDFThumbnail = oldImage, oldVideo, oldPDF
	})
	called := &[]string{}
	generateImageThumbnail = func([]byte) ([]byte, error) {
		*called = append(*called, "image")
		return []byte("generated"), nil
	}
	generateVideoThumbnail = func([]byte, string) ([]byte, error) {
		*called = append(*called, "video")
		return []byte("generated"), nil
	}
	generatePDFThumbnail = func([]byte) ([]byte, error) {
		*called = append(*called, "pdf")
		return []byte("generated"), nil
	}
	return called
}

func thumbnailOf(message *waE2E.Message) []byte {
	switch {
	case message.GetImageMessage() != nil:
		return message.GetImageMessage().JPEGThumbnail
	case message.GetVideoMessage() != nil:
		return message.GetVideoMessage().JPEGThumbnail
	default:
		return message.GetDocumentMessage().GetJPEGThumbnail()
	}
}

func TestThumbnailOfAMediaSend(t *testing.T) {
	useTempLog(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local))
	thumbnail := testJPEG(t, 40, 30)
	files := map[string]string{ // file name to the generator that /v1 uses
		"a.jpg": "image", "a.mp4": "video", "a.pdf": "pdf", "a.txt": "",
	}
	for fileName, generator := range files {
		t.Run(fileName, func(t *testing.T) {
			called := countGenerators(t)
			send := func(ctx context.Context) []byte {
				client := &fakeClient{}
				got := sendMediaFileWith(ctx, client, []string{"111"}, []byte("x"), fileName, "hi")
				if got["111"].ID != "ID-1" || len(client.sent) != 1 {
					t.Fatalf("result = %v, sent %d messages, want one", got, len(client.sent))
				}
				return thumbnailOf(client.sent[0].msg)
			}

			if got := send(WithCallerThumbnail(context.Background(), thumbnail)); !bytes.Equal(got, thumbnail) {
				t.Errorf("thumbnail = %q, want the caller's", got)
			}
			for _, none := range [][]byte{nil, {}} {
				if got := send(WithCallerThumbnail(context.Background(), none)); got != nil {
					t.Errorf("thumbnail = %q, want none", got)
				}
			}
			if len(*called) != 0 {
				t.Errorf("generators called: %v, want none", *called)
			}

			// Without a decision of the caller the server makes one, as before.
			got := send(context.Background())
			if generator == "" {
				if got != nil || len(*called) != 0 {
					t.Errorf("thumbnail = %q, generators %v, want none", got, *called)
				}
				return
			}
			if string(got) != "generated" || len(*called) != 1 || (*called)[0] != generator {
				t.Errorf("thumbnail = %q, generators %v, want one from %s", got, *called, generator)
			}
		})
	}
}

func TestImageSendStillMakesARealThumbnail(t *testing.T) {
	useTempLog(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local))
	client := &fakeClient{}
	sendMediaFileWith(context.Background(), client, []string{"111"}, testJPEG(t, 600, 400), "a.jpg", "")
	if CheckThumbnail(thumbnailOf(client.sent[0].msg)) != nil {
		t.Error("the picture went out without a generated JPEG thumbnail")
	}
}

func TestAudioIgnoresTheThumbnail(t *testing.T) {
	useTempLog(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local))
	called := countGenerators(t)
	client := &fakeClient{}
	ctx := WithCallerThumbnail(context.Background(), testJPEG(t, 40, 30))

	got := sendMediaFileWith(ctx, client, []string{"111"}, []byte("x"), "a.mp3", "")

	if got["111"].ID != "ID-1" || client.sent[0].msg.GetAudioMessage() == nil || len(*called) != 0 {
		t.Errorf("result = %v, message %v, generators %v, want a plain audio message", got, client.sent[0].msg, *called)
	}
}

func TestCheckThumbnail(t *testing.T) {
	small := testJPEG(t, 40, 30)
	padded := func(size int) []byte {
		return append(bytes.Clone(small), make([]byte, size-len(small))...)
	}
	var pngPicture bytes.Buffer
	if err := png.Encode(&pngPicture, image.NewGray(image.Rect(0, 0, 40, 30))); err != nil {
		t.Fatal(err)
	}
	// The frame header holds the height and the width behind FF C0, the length
	// and the precision.
	noPixels := bytes.Clone(small)
	frame := bytes.Index(noPixels, []byte{0xFF, 0xC0})
	copy(noPixels[frame+5:], []byte{0, 0, 0, 0})

	cases := []struct {
		name string
		data []byte
		want error
	}{
		{"small", small, nil},
		{"largest side", testJPEG(t, MaxThumbnailSide, 1), nil},
		{"largest file", padded(MaxThumbnailBytes), nil},
		{"file too large", padded(MaxThumbnailBytes + 1), errThumbnailTooLarge},
		{"too wide", testJPEG(t, MaxThumbnailSide+1, 1), errThumbnailDimensions},
		{"too high", testJPEG(t, 1, MaxThumbnailSide+1), errThumbnailDimensions},
		{"no pixels", noPixels, errThumbnailDimensions},
		{"empty", nil, errThumbnailNotJPEG},
		{"text", []byte("not a picture"), errThumbnailNotJPEG},
		{"png", pngPicture.Bytes(), errThumbnailNotJPEG},
		{"only the first bytes", small[:20], errThumbnailNotJPEG},
	}
	for _, tc := range cases {
		if err := CheckThumbnail(tc.data); !errors.Is(err, tc.want) {
			t.Errorf("%s: error %v, want %v", tc.name, err, tc.want)
		}
	}
}
