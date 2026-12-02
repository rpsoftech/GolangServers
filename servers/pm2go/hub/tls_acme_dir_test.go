package hub

import "testing"

func TestACMEClientDirectoryOverride(t *testing.T) {
	t.Setenv(EnvACMEDirectory, "")
	if acmeClient() != nil {
		t.Fatal("no override must keep the autocert default")
	}
	t.Setenv(EnvACMEDirectory, " https://pebble:14000/dir ")
	c := acmeClient()
	if c == nil || c.DirectoryURL != "https://pebble:14000/dir" {
		t.Fatalf("client = %+v", c)
	}
}
