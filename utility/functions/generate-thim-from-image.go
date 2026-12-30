package utility_functions

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"sync"

	"github.com/prplecake/go-thumbnail"
)

const (
	// sniffLength is how many bytes go-thumbnail reads to find the type. It
	// does not check that there are that many.
	sniffLength = 512
	// maxThumbnailAspect refuses very long pictures: the thumbnail keeps the
	// shape, so they would need a lot of memory.
	maxThumbnailAspect = 10
	// maxThumbnailPixels refuses pictures that need too much memory: a small
	// file can hold a huge picture, and a decoded pixel takes up to 8 bytes.
	maxThumbnailPixels = 50_000_000
	// maxThumbnailBytes caps the thumbnail, which travels inside the message.
	maxThumbnailBytes = 512 << 10
)

var (
	errTooManyPixels = errors.New("thumbnail: the picture has too many pixels")
	errNoPixels      = errors.New("thumbnail: the picture has no pixels")
)

// thumbnailLock lets one picture at a time be decoded. Many large pictures at
// once would use up the memory, and that ends the process.
var thumbnailLock sync.Mutex

// ImageThumbnail returns a small copy of a JPEG or PNG picture. On an error it
// returns no data, so the caller sends the picture without a thumbnail.
func ImageThumbnail(fileBytes []byte) (thumb []byte, err error) {
	// The bytes come from API callers. A decoder that panics on them must not
	// end the process.
	defer func() {
		if r := recover(); r != nil {
			thumb, err = nil, fmt.Errorf("thumbnail: %v", r)
		}
	}()

	size, _, err := image.DecodeConfig(bytes.NewReader(fileBytes))
	if err != nil {
		return nil, err
	}
	if size.Width <= 0 || size.Height <= 0 {
		return nil, errNoPixels
	}
	if int64(size.Width)*int64(size.Height) > maxThumbnailPixels {
		return nil, errTooManyPixels
	}
	if size.Width > maxThumbnailAspect*size.Height || size.Height > maxThumbnailAspect*size.Width {
		return nil, errors.New("thumbnail: the picture is too long")
	}
	if cap(fileBytes) < sniffLength {
		fileBytes = append(make([]byte, 0, sniffLength), fileBytes...)
	}

	thumbnailLock.Lock()
	defer thumbnailLock.Unlock()

	// A new generator for every picture: it keeps the size of the last
	// thumbnail and would start the next one from it.
	gen := thumbnail.NewGenerator(thumbnail.Generator{Scaler: "CatmullRom"})
	i, err := gen.NewImageFromByteArray(fileBytes)
	if err != nil {
		return nil, err
	}
	thumb, err = gen.CreateThumbnail(i)
	if err != nil {
		return nil, err
	}
	if len(thumb) > maxThumbnailBytes {
		return nil, errors.New("thumbnail: the result is too big")
	}
	return thumb, nil
}
