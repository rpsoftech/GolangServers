package updater_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/utility/updater"
	"github.com/rpsoftech/golang-servers/utility/updater/updatertest"
)

func cfgFor(s *updatertest.Server) updater.Config {
	return updater.Config{Component: s.Component, Env: "STAGING", KVBaseURL: s.KVBaseURL(),
		HTTPClient: s.Client(), RequireHTTPS: true}
}

func TestFetchVerifiesAndUnpacks(t *testing.T) {
	s := updatertest.New(t, "demo")
	bin := []byte("#!/bin/sh\necho hi\n")
	s.Publish(updatertest.Release{Version: 5, Binary: bin})
	rel, newer, err := updater.Latest(context.Background(), cfgFor(s), 4)
	if err != nil || !newer || rel.Version != 5 {
		t.Fatalf("Latest = %+v newer=%v err=%v", rel, newer, err)
	}
	dst := filepath.Join(t.TempDir(), "demo.new")
	if err := updater.Fetch(context.Background(), cfgFor(s), rel, dst); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, bin) {
		t.Fatalf("content = %q", got)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(dst); fi.Mode().Perm() != 0o755 {
			t.Fatalf("mode = %v", fi.Mode())
		}
	}
}

func TestFetchRejectsBadReleases(t *testing.T) {
	cases := map[string]updatertest.Release{
		"bad signature": {Version: 6, Binary: []byte("x"), BadSignature: true},
		"unsigned":      {Version: 6, Binary: []byte("x"), Unsigned: true},
		"bad hash":      {Version: 6, Binary: []byte("x"), BadHash: true},
		"replayed":      {Version: 6, Binary: []byte("x"), OtherKey: "STAGING_demo_windows_386"},
		"truncated":     {Version: 6, Binary: bytes.Repeat([]byte("abcdefgh"), 4096), Truncate: true},
	}
	for name, rel := range cases {
		t.Run(name, func(t *testing.T) {
			s := updatertest.New(t, "demo")
			s.Publish(rel)
			dst := filepath.Join(t.TempDir(), "demo.new")
			r, newer, err := updater.Latest(context.Background(), cfgFor(s), 1)
			if err == nil && newer {
				err = updater.Fetch(context.Background(), cfgFor(s), r, dst)
			}
			if err == nil {
				t.Fatal("accepted a bad release")
			}
			if _, e := os.Stat(dst); e == nil {
				t.Fatal("a file was left behind")
			}
			if name != "truncated" && name != "bad hash" && s.Hits("/files/"+updater.GetFileKey("STAGING", "demo", runtime.GOOS, runtime.GOARCH)+"_6.gz") != 0 {
				t.Fatal("downloaded a release whose signature is wrong")
			}
		})
	}
}

func TestSizeCapsAndHTTPS(t *testing.T) {
	s := updatertest.New(t, "demo")
	s.Publish(updatertest.Release{Version: 2, Binary: bytes.Repeat([]byte("a"), 1<<20)})
	c := cfgFor(s)
	rel, _, err := updater.Latest(context.Background(), c, 0)
	if err != nil {
		t.Fatal(err)
	}
	c.MaxBinaryBytes = 1000
	if err := updater.Fetch(context.Background(), c, rel, filepath.Join(t.TempDir(), "x")); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("binary cap: %v", err)
	}
	c = cfgFor(s)
	c.MaxDownloadBytes = 10
	if err := updater.Fetch(context.Background(), c, rel, filepath.Join(t.TempDir(), "x")); err == nil {
		t.Fatal("download cap not enforced")
	}
	c = cfgFor(s)
	c.KVBaseURL = strings.Replace(c.KVBaseURL, "https://", "http://", 1)
	if _, _, err := updater.Latest(context.Background(), c, 0); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http KV accepted: %v", err)
	}
}
