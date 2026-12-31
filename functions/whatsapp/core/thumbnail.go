package whatsapp_core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"strings"

	utility_functions "github.com/rpsoftech/golang-servers/utility/functions"
	whatsapp_utility "github.com/rpsoftech/golang-servers/utility/whatsapp/utility"
)

const (
	// MaxThumbnailBytes caps a thumbnail of the caller, because it travels
	// inside the message. It is the same limit as for a generated one, see
	// utility_functions.ImageThumbnail.
	MaxThumbnailBytes = 512 << 10
	// MaxThumbnailSide caps the width and the height in pixels. The phone that
	// gets the message decodes the picture, and a small file can hold a huge one.
	MaxThumbnailSide = 2048
)

var (
	errThumbnailTooLarge   = fmt.Errorf("the thumbnail is larger than %d KB", MaxThumbnailBytes>>10)
	errThumbnailNotJPEG    = errors.New("the thumbnail is not a JPEG picture")
	errThumbnailDimensions = fmt.Errorf("the thumbnail must be 1 to %d pixels wide and high", MaxThumbnailSide)
)

// The thumbnail generators. Tests replace them.
var (
	generateImageThumbnail = utility_functions.ImageThumbnail
	generateVideoThumbnail = utility_functions.GenerateVideoThumbnail
	generatePDFThumbnail   = whatsapp_utility.ExtractFirstPage
)

// CheckThumbnail reports why data cannot be used as a thumbnail. It reads the
// size from the JPEG header and does not decode the picture.
func CheckThumbnail(data []byte) error {
	if len(data) > MaxThumbnailBytes {
		return errThumbnailTooLarge
	}
	size, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return errThumbnailNotJPEG
	}
	if size.Width < 1 || size.Height < 1 || size.Width > MaxThumbnailSide || size.Height > MaxThumbnailSide {
		return errThumbnailDimensions
	}
	return nil
}

type callerThumbnailKey struct{}

// WithCallerThumbnail makes the media sends that use ctx take thumbnail as it
// is and never make one themselves. Without a thumbnail (nil or empty) the
// media goes out without. The caller checks it with CheckThumbnail first. Audio
// has no thumbnail and ignores it.
func WithCallerThumbnail(ctx context.Context, thumbnail []byte) context.Context {
	if len(thumbnail) == 0 {
		thumbnail = nil
	}
	return context.WithValue(ctx, callerThumbnailKey{}, thumbnail)
}

// CallerThumbnail returns the thumbnail set by WithCallerThumbnail, nil for
// none. ok is false when the caller left the thumbnail to the server.
func CallerThumbnail(ctx context.Context) (thumbnail []byte, ok bool) {
	thumbnail, ok = ctx.Value(callerThumbnailKey{}).([]byte)
	return thumbnail, ok
}

func imageThumbnail(ctx context.Context, fileByte []byte) ([]byte, error) {
	if thumbnail, ok := CallerThumbnail(ctx); ok {
		return thumbnail, nil
	}
	return generateImageThumbnail(fileByte)
}

func videoThumbnail(ctx context.Context, fileByte []byte, fileName string) ([]byte, error) {
	if thumbnail, ok := CallerThumbnail(ctx); ok {
		return thumbnail, nil
	}
	return generateVideoThumbnail(fileByte, fileName)
}

// documentThumbnail takes a thumbnail of the caller for every document. The
// server can make one only for a PDF.
func documentThumbnail(ctx context.Context, fileByte []byte, mimeType string) ([]byte, error) {
	if thumbnail, ok := CallerThumbnail(ctx); ok {
		return thumbnail, nil
	}
	if !strings.Contains(mimeType, "pdf") {
		return nil, nil
	}
	return generatePDFThumbnail(fileByte)
}
