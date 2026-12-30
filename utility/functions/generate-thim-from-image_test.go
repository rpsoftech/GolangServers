package utility_functions

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"sync"
	"testing"
)

func testJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The size of a thumbnail depends on its own picture only, not on the pictures
// before it. Run with -race: many requests make thumbnails at the same time.
func TestImageThumbnailSizeDoesNotDrift(t *testing.T) {
	wide, tall := testJPEG(t, 640, 360), testJPEG(t, 360, 640)
	check := func(picture []byte, width, height int) {
		thumb, err := ImageThumbnail(picture)
		if err != nil {
			t.Error(err)
			return
		}
		size, err := jpeg.DecodeConfig(bytes.NewReader(thumb))
		if err != nil || size.Width != width || size.Height != height {
			t.Errorf("thumbnail is %dx%d (%v), want %dx%d", size.Width, size.Height, err, width, height)
		}
	}
	for range 4 {
		check(wide, 533, 300)
	}
	for range 4 {
		check(tall, 168, 300)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { check(wide, 533, 300) })
	}
	wg.Wait()
}

func TestImageThumbnailOfAVerySmallPicture(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	thumb, err := ImageThumbnail(bytes.Clone(buf.Bytes())[:buf.Len():buf.Len()])
	if err != nil || len(thumb) == 0 {
		t.Errorf("got %d bytes, %v; want a thumbnail", len(thumb), err)
	}
}

// A small file can hold a picture that needs gigabytes of memory. It must be
// refused from its header, before it is decoded.
func TestImageThumbnailRefusesHugePictures(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	// The header chunk: 8 bytes signature, 4 length, 4 type, then width,
	// height and 5 more bytes, then the checksum.
	data := buf.Bytes()
	binary.BigEndian.PutUint32(data[16:], 20000)
	binary.BigEndian.PutUint32(data[20:], 20000)
	binary.BigEndian.PutUint32(data[29:], crc32.ChecksumIEEE(data[12:29]))
	if thumb, err := ImageThumbnail(data); !errors.Is(err, errTooManyPixels) || len(thumb) != 0 {
		t.Errorf("got %d bytes, %v; want no data and errTooManyPixels", len(thumb), err)
	}
}

// A JPEG header can say that the picture has no pixels. It must be refused, not
// end in a panic.
func TestImageThumbnailRefusesPicturesWithoutPixels(t *testing.T) {
	picture := testJPEG(t, 640, 360)
	header := bytes.Index(picture, []byte{0xFF, 0xC0}) // then length, precision, height, width
	if header < 0 {
		t.Fatal("the test picture has no size header")
	}
	copy(picture[header+5:], []byte{0, 0, 0, 0})
	if thumb, err := ImageThumbnail(picture); !errors.Is(err, errNoPixels) || len(thumb) != 0 {
		t.Errorf("got %d bytes, %v; want no data and errNoPixels", len(thumb), err)
	}
}

// An unusable picture must not come back as its own thumbnail.
func TestImageThumbnailReturnsNoDataOnError(t *testing.T) {
	webp := append([]byte("RIFF\x00\x00\x10\x00WEBPVP8 "), make([]byte, 4096)...)
	cases := map[string][]byte{
		"empty": nil, "text": []byte("not found"), "webp": webp,
		"damaged":   testJPEG(t, 640, 360)[:700],
		"very long": testJPEG(t, 4000, 10),
	}
	for name, data := range cases {
		if thumb, err := ImageThumbnail(data); err == nil || len(thumb) != 0 {
			t.Errorf("%s: got %d bytes, %v; want no data and an error", name, len(thumb), err)
		}
	}
}
