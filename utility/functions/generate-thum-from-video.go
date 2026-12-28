package utility_functions

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
)

// videoThumbnailFilter scales the shorter side to 200 and crops the middle to
// 200x200. See https://gist.github.com/TimothyRHuertas/b22e1a252447ab97aa0f8de7c65f96b8
const videoThumbnailFilter = `scale='if(gt(iw,ih),-1,200):if(gt(iw,ih),200,-1)', crop=200:200:exact=1`

// GenerateVideoThumbnail returns a JPEG of the first frame. It needs ffmpeg on
// the PATH. The file name comes from the caller of the API, so it is never
// used in a path or a command; ffmpeg finds the format from the data.
func GenerateVideoThumbnail(fileBytes []byte, _ string) ([]byte, error) {
	tempDir, err := os.MkdirTemp("", "thumbnail*")
	if err != nil {
		return []byte{}, err
	}
	defer os.RemoveAll(tempDir)

	videoPath := filepath.Join(tempDir, "video")
	if err := os.WriteFile(videoPath, fileBytes, 0o600); err != nil {
		return []byte{}, err
	}
	thumbnailPath := filepath.Join(tempDir, "thumbnail.jpeg")

	// Run ffmpeg directly and not through a shell.
	ffCmd := exec.Command("ffmpeg", "-i", videoPath, "-an", "-q", "0", "-vf", videoThumbnailFilter, "-vframes", "1", thumbnailPath)

	// getting real error msg : https://stackoverflow.com/questions/18159704/how-to-debug-exit-status-1-error-when-running-exec-command-in-golang
	output, err := ffCmd.CombinedOutput()
	if err != nil {
		log.Println(fmt.Sprint(err) + ": " + string(output))
		return []byte{}, err
	}
	return os.ReadFile(thumbnailPath)
}
