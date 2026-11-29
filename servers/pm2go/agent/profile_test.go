package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
)

func TestUploadProfileSendsKeyQueryAndBody(t *testing.T) {
	var gotAuth, gotQuery, gotPath, gotMethod string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotQuery, gotPath, gotMethod = r.Header.Get("Authorization"), r.URL.RawQuery, r.URL.Path, r.Method
		gotBody, _ = io.ReadAll(r.Body)
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	link := common.LinkConfig{HubURL: srv.URL + "/base/", Key: "k3y", Machine: "box1"}
	cmd := common.Command{Action: "profile", Target: "api", Name: "cpu", Count: 5, Job: "abc"}
	res := daemon.ProfileResult{Data: []byte("PROFILE"), Name: "api", Instance: 2, PID: 41}
	if err := uploadProfile(context.Background(), link, cmd, res); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PUT" || gotPath != "/base/agent/profiles" || gotAuth != "Bearer k3y" || string(gotBody) != "PROFILE" {
		t.Fatalf("request: %s %s auth=%q body=%q", gotMethod, gotPath, gotAuth, gotBody)
	}
	for _, want := range []string{"job=abc", "machine=box1", "proc=api", "kind=cpu", "seconds=5", "instance=2", "pid=41"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("query %q lacks %s", gotQuery, want)
		}
	}
}

func TestUploadProfileReportsRefusals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad agent key", 401)
	}))
	defer srv.Close()
	err := uploadProfile(context.Background(), common.LinkConfig{HubURL: srv.URL, Key: "x", Machine: "m"},
		common.Command{Job: "j", Name: "heap"}, daemon.ProfileResult{Data: []byte("x"), Name: "api"})
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "bad agent key") {
		t.Fatalf("err = %v", err)
	}
	if _, err := profileURL("ftp://hub", nil); err == nil {
		t.Fatal("ftp hub accepted")
	}
	a := &Agent{}
	if _, err := a.profile(common.Command{Action: "profile"}); err == nil || !strings.Contains(err.Error(), "job") {
		t.Fatalf("missing job: %v", err)
	}
}
