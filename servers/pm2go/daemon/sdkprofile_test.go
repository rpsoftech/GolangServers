package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// ---- reassembly ----

func chunksOf(data []byte, size int) [][]byte {
	var out [][]byte
	for len(data) > size {
		out, data = append(out, data[:size]), data[size:]
	}
	return append(out, data)
}

func TestAssemblerInOrderOutOfOrderAndDuplicates(t *testing.T) {
	data := bytes.Repeat([]byte("abcdefgh"), 100)
	parts := chunksOf(data, 128) // 7 chunks
	last := len(parts) - 1

	a := newProfileAssembler(1 << 20)
	for i, p := range parts {
		if err := a.add(i, p, i == last); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := a.bytes(); err != nil || !bytes.Equal(got, data) || !a.complete() {
		t.Fatalf("in order: %v", err)
	}

	a = newProfileAssembler(1 << 20)
	for _, i := range []int{3, 6, 0, 5, 1, 4, 2} { // the last chunk is not the final arrival
		if err := a.add(i, parts[i], i == last); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := a.bytes(); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("out of order: %v", err)
	}

	a = newProfileAssembler(1 << 20)
	for _, i := range []int{0, 0, 1, 2, 1, 3, 4, 5, 6, 6} { // identical duplicates are harmless
		if err := a.add(i, parts[i], i == last); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := a.bytes(); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("duplicates: %v", err)
	}
}

func TestAssemblerRejectsBadInput(t *testing.T) {
	a := newProfileAssembler(1 << 20)
	if err := a.add(0, []byte("one"), false); err != nil {
		t.Fatal(err)
	}
	if err := a.add(0, []byte("two"), false); err == nil || !strings.Contains(err.Error(), "different content") {
		t.Fatalf("conflicting duplicate: %v", err)
	}
	if err := a.add(-1, nil, false); err == nil {
		t.Fatal("negative sequence number accepted")
	}
	if err := a.add(maxProfileChunks, nil, false); err == nil {
		t.Fatal("huge sequence number accepted")
	}
	if err := a.add(1, make([]byte, profileChunkMax+1), false); err == nil {
		t.Fatal("oversized chunk accepted")
	}
	if err := a.add(2, []byte("x"), true); err != nil {
		t.Fatal(err)
	}
	if err := a.add(3, []byte("x"), false); err == nil || !strings.Contains(err.Error(), "past the last") {
		t.Fatalf("chunk after last: %v", err)
	}
	if err := a.add(1, []byte("x"), true); err == nil {
		t.Fatal("a second, different last chunk was accepted")
	}
	b := newProfileAssembler(1 << 20)
	_ = b.add(5, []byte("x"), false)
	if err := b.add(2, []byte("x"), true); err == nil {
		t.Fatal("last chunk below an existing chunk accepted")
	}
}

func TestAssemblerTruncated(t *testing.T) {
	a := newProfileAssembler(1 << 20)
	_ = a.add(0, []byte("a"), false)
	_ = a.add(2, []byte("c"), true) // chunk 1 is missing
	if a.complete() {
		t.Fatal("complete with a gap")
	}
	if _, err := a.bytes(); err == nil || !strings.Contains(err.Error(), "truncated") || !strings.Contains(err.Error(), "missing chunk 1") {
		t.Fatalf("gap: %v", err)
	}
	b := newProfileAssembler(1 << 20)
	_ = b.add(0, []byte("a"), false)
	if _, err := b.bytes(); err == nil || !strings.Contains(err.Error(), "last chunk never arrived") {
		t.Fatalf("no last chunk: %v", err)
	}
}

func TestAssemblerSizeCap(t *testing.T) {
	a := newProfileAssembler(300)
	for i := 0; i < 3; i++ {
		if err := a.add(i, make([]byte, 100), false); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.add(3, []byte("x"), true); err == nil || !strings.Contains(err.Error(), "larger than the limit") {
		t.Fatalf("over the cap: %v", err)
	}
	// the real limit is 64 MB
	if MaxProfileBytes != 64<<20 {
		t.Fatalf("limit = %d", MaxProfileBytes)
	}
}

// ---- the handler on a connection ----

func chunkMsg(id string, seq int, data []byte, last bool) []byte {
	b, _ := json.Marshal(map[string]any{"type": "profile_chunk", "id": id, "seq": seq,
		"data": base64.StdEncoding.EncodeToString(data), "last": last})
	return b
}

func TestChunkHandlerFinishesTheJob(t *testing.T) {
	c := &sdkConn{}
	j := &profileJob{id: "p1", asm: newProfileAssembler(1 << 20), done: make(chan struct{})}
	c.prof = j
	if err := c.onProfileChunk(chunkMsg("p1", 1, []byte("world"), true)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-j.done:
		t.Fatal("finished with a missing chunk")
	default:
	}
	_ = c.onProfileChunk(chunkMsg("other", 0, []byte("zzz"), false)) // another capture: ignored
	_ = c.onProfileChunk(chunkMsg("p1", 0, []byte("hello "), false))
	<-j.done
	if j.err != nil || string(j.data) != "hello world" {
		t.Fatalf("result %q %v", j.data, j.err)
	}
	_ = c.onProfileChunk(chunkMsg("p1", 0, []byte("late"), false)) // after the end: ignored, no panic

	if err := c.onProfileChunk([]byte(`{"type":"profile_chunk","id":"p1","seq":0,"data":"!!"}`)); err == nil {
		t.Fatal("bad base64 accepted")
	}
	// an over-cap profile ends the job with an error
	j2 := &profileJob{id: "p2", asm: newProfileAssembler(8), done: make(chan struct{})}
	c.prof = j2
	_ = c.onProfileChunk(chunkMsg("p2", 0, []byte("0123456789"), false))
	<-j2.done
	if j2.err == nil || !strings.Contains(j2.err.Error(), "larger than the limit") {
		t.Fatalf("cap: %v", j2.err)
	}
	// profile_error from the app
	j3 := &profileJob{id: "p3", asm: newProfileAssembler(8), done: make(chan struct{})}
	c.prof = j3
	_ = c.onProfileError([]byte(`{"type":"profile_error","id":"p3","message":"cpu profiling is already in use"}`))
	<-j3.done
	if j3.err == nil || !strings.Contains(j3.err.Error(), "already in use") {
		t.Fatalf("app error: %v", j3.err)
	}
}
