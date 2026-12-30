package utility_functions

import (
	"bytes"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// useTempDir points os.MkdirTemp at a new directory and returns it.
func useTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, dir)
	}
	return dir
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("files left behind: %v", entries)
	}
}

func TestGenerateVideoThumbnailIgnoresTheCallersFileName(t *testing.T) {
	root := useTempDir(t)
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, work)
	}
	marker := filepath.Join(root, "marker")
	t.Setenv("THUMBNAIL_TEST_MARKER", marker)

	names := []string{
		"$(touch $THUMBNAIL_TEST_MARKER).mp4",
		"`touch $THUMBNAIL_TEST_MARKER`.mp4",
		`a"; touch "$THUMBNAIL_TEST_MARKER"; ".mp4`,
		"../../outside.mp4",
	}
	for _, name := range names {
		if _, err := GenerateVideoThumbnail([]byte("not a video"), name); err == nil {
			t.Errorf("%q: want an error for data that is not a video", name)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%q was run as a command", name)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "outside.mp4")); err == nil {
		t.Error("a file was written outside the working directory")
	}
	assertEmptyDir(t, work)
}

func TestGenerateVideoThumbnailMakesAJPEG(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	for name, size := range map[string]string{"wide": "640x360", "tall": "360x640"} {
		t.Run(name, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "source.mp4")
			output, err := exec.Command("ffmpeg", "-f", "lavfi", "-i", "testsrc=duration=1:size="+size, "-pix_fmt", "yuv420p", source).CombinedOutput()
			if err != nil {
				t.Skipf("could not make a test video: %v: %s", err, output)
			}
			video, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			temp := useTempDir(t)
			thumb, err := GenerateVideoThumbnail(video, `my "holiday" video.mp4`)
			if err != nil {
				t.Fatal(err)
			}
			config, err := jpeg.DecodeConfig(bytes.NewReader(thumb))
			if err != nil {
				t.Fatal(err)
			}
			if config.Width != 200 || config.Height != 200 {
				t.Errorf("thumbnail is %dx%d, want 200x200", config.Width, config.Height)
			}
			assertEmptyDir(t, temp)
		})
	}
}

// A video that keeps ffmpeg busy must not hold up the send for ever.
func TestGenerateVideoThumbnailStopsAHangingFfmpeg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ffmpeg is a shell script")
	}
	bin := t.TempDir()
	// The sleep is a child process that keeps the output open after the kill.
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte("#!/bin/sh\nsleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	temp := useTempDir(t)
	limit := videoThumbnailTimeout
	videoThumbnailTimeout = 100 * time.Millisecond
	t.Cleanup(func() { videoThumbnailTimeout = limit })

	start := time.Now()
	thumb, err := GenerateVideoThumbnail([]byte("a video"), "video.mp4")
	if err == nil || len(thumb) != 0 {
		t.Errorf("got %d bytes, %v; want no data and an error", len(thumb), err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("it took %s", took)
	}
	assertEmptyDir(t, temp)
}
