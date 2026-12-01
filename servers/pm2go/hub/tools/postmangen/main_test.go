package main

import (
	"bytes"
	"os"
	"testing"
)

// The checked-in collection must equal what the generator makes from the spec.
func TestCollectionIsCurrent(t *testing.T) {
	spec, err := os.ReadFile("../../openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	a, err := generate(spec)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := generate(spec)
	if !bytes.Equal(a, b) {
		t.Fatal("generation is not deterministic")
	}
	cur, err := os.ReadFile("../../postman/pm2go-hub.postman_collection.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(cur, []byte("\r\n"), []byte("\n")), a) {
		t.Fatal("hub/postman/pm2go-hub.postman_collection.json is stale: run go run ./servers/pm2go/hub/tools/postmangen from the repository root")
	}
}
