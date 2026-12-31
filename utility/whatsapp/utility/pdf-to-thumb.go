// go-fitz needs CGO; without it the purego fallback panics at init when
// libmupdf is missing, so non-CGO builds use the placeholder thumbnail.
//go:build !windows && cgo

package whatsapp_utility

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"os"
	"path/filepath"

	"github.com/gen2brain/go-fitz"
	utility_functions "github.com/rpsoftech/golang-servers/utility/functions"
	"github.com/rpsoftech/golang-servers/utility/ops/levellog"
)

func ExtractFirstPage(pdfBytes []byte) ([]byte, error) {
	doc, err := fitz.NewFromMemory(pdfBytes)
	if err != nil {
		levellog.Warnf("Error opening PDF: %v", err)
		return []byte{}, err
	}
	defer doc.Close()

	outputDir := filepath.Join(".", "output_images")

	if exist, _ := utility_functions.Exist(outputDir); !exist {
		err := os.Mkdir(outputDir, 0755)
		if err != nil {
			levellog.Warnf("Error creating output directory: %v", err)
			return []byte{}, err

		}
	}

	img, err := doc.Image(0)
	if err != nil {
		levellog.Warnf("Error extracting image from page: %v", err)
		return []byte{}, err
	}

	// baseName := filepath.Base(pdfPath)

	// outputFileName := fmt.Sprintf("first_page_%s.jpg", baseName)
	// outputFilePath := filepath.Join(outputDir, outputFileName)

	// f, err := os.Create(outputFilePath)
	// if err != nil {
	// 	fmt.Println("Error creating image file:", err)
	// 	return err
	// }
	// img.
	buf := new(bytes.Buffer)
	// bufio.
	// err := jpeg.Encode(buf, new_image, nil)
	// send_s3 := buf.Bytes()
	// bytes.
	err = jpeg.Encode(buf, img, &jpeg.Options{Quality: jpeg.DefaultQuality})
	if err != nil {
		levellog.Warnf("Error encoding image to JPEG: %v", err)
		return []byte{}, err
	}

	// f.Close()

	// fmt.Printf("PDF first page converted to image successfully: %s\n", pdfPath)
	return buf.Bytes(), nil
}
