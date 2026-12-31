package whatsapp_server_apis

import (
	"context"
	"encoding/base64"
	"io"
	"mime/multipart"

	"github.com/gofiber/fiber/v3"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
)

// apiThumbnail is the optional thumbnail of a version 2 media send. It is not
// part of the shared request structs: version 1 ignores the field, also when it
// holds something that is not a string.
type apiThumbnail struct {
	Thumbnail string `json:"thumbnail" form:"thumbnail"` // base64 of a JPEG
}

// lookupMediaConnection is lookupConnection for a media send. In version 2 the
// connection sends every file with the thumbnail of the request, or without
// one, and never makes one. Version 1 makes its own, as before.
func lookupMediaConnection(c fiber.Ctx, token string) (whatsappSender, error) {
	if !answersMessageIDs(c) {
		return lookupConnection(c, token)
	}
	thumbnail, err := requestThumbnail(c)
	if err != nil {
		return nil, err
	}
	connection, err := lookupConnection(c, token)
	if err != nil {
		return nil, err
	}
	return thumbnailSender{connection, thumbnail}, nil
}

// requestThumbnail reads and checks the thumbnail of the request. It returns
// nil when there is none. The bytes are a copy, see cloneAll.
func requestThumbnail(c fiber.Ctx) ([]byte, error) {
	thumbnail, err := readThumbnail(c)
	if err != nil {
		return nil, invalidThumbnail(err)
	}
	if thumbnail == nil {
		return nil, nil
	}
	if err := whatsapp_core.CheckThumbnail(thumbnail); err != nil {
		return nil, invalidThumbnail(err)
	}
	return thumbnail, nil
}

func invalidThumbnail(err error) error {
	return invalidInput("Invalid Thumbnail", err.Error())
}

// readThumbnail takes the file part `thumbnail` of a multipart form, or the
// base64 field of that name in any kind of body.
func readThumbnail(c fiber.Ctx) ([]byte, error) {
	encoded := ""
	if form, err := c.MultipartForm(); err == nil {
		if files := form.File["thumbnail"]; len(files) > 0 {
			return readThumbnailFile(files[0])
		}
		if values := form.Value["thumbnail"]; len(values) > 0 {
			encoded = values[0]
		}
	} else {
		body := new(apiThumbnail)
		if err := c.Bind().Body(body); err != nil {
			return nil, err
		}
		encoded = body.Thumbnail
	}
	if encoded == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(encoded)
}

// readThumbnailFile reads no more than what CheckThumbnail needs to refuse a
// file that is too large.
func readThumbnailFile(file *multipart.FileHeader) ([]byte, error) {
	src, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer src.Close()
	return io.ReadAll(io.LimitReader(src, whatsapp_core.MaxThumbnailBytes+1))
}

// thumbnailSender sends media with the thumbnail of the caller. A nil thumbnail
// means none.
type thumbnailSender struct {
	whatsappSender
	thumbnail []byte
}

func (s thumbnailSender) SendMediaFileFromURLs(ctx context.Context, to []string, mediaURL []string, msg string) {
	s.whatsappSender.SendMediaFileFromURLs(whatsapp_core.WithCallerThumbnail(ctx, s.thumbnail), to, mediaURL, msg)
}

func (s thumbnailSender) SendMediaFileFromURL(ctx context.Context, to []string, mediaURL string, fileName string, msg string) whatsapp_core.SendResults {
	return s.whatsappSender.SendMediaFileFromURL(whatsapp_core.WithCallerThumbnail(ctx, s.thumbnail), to, mediaURL, fileName, msg)
}

func (s thumbnailSender) SendMediaFileBase64(ctx context.Context, to []string, base64Data string, fileName string, msg string) whatsapp_core.SendResults {
	return s.whatsappSender.SendMediaFileBase64(whatsapp_core.WithCallerThumbnail(ctx, s.thumbnail), to, base64Data, fileName, msg)
}

func (s thumbnailSender) SendMediaFileWithPath(ctx context.Context, to []string, filePath string, fileName string, msg string) whatsapp_core.SendResults {
	return s.whatsappSender.SendMediaFileWithPath(whatsapp_core.WithCallerThumbnail(ctx, s.thumbnail), to, filePath, fileName, msg)
}
