package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
)

// uploadWait bounds one profile upload (up to 64 MB over a slow link).
const uploadWait = 10 * time.Minute

// profile runs the hub command "profile": capture through the SDK socket and
// upload the result to the hub over HTTP (PUT /agent/profiles, agent key), so a
// big body never blocks the WebSocket. The command result carries the id.
func (a *Agent) profile(c common.Command) (json.RawMessage, error) {
	if c.Job == "" {
		return nil, errors.New("job is required")
	}
	res, err := a.m.CaptureProfile(c.Target, c.Instance, c.Name, c.Count)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	link := a.link
	a.mu.Unlock()
	if err := uploadProfile(context.Background(), link, c, res); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"id": c.Job, "size": len(res.Data)})
}

// profileURL is the upload endpoint for a hub address from link.json.
func profileURL(hub string, q url.Values) (string, error) {
	u, err := url.Parse(hub)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("hub url must start with http:// or https://")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/agent/profiles"
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func uploadProfile(ctx context.Context, link common.LinkConfig, c common.Command, res daemon.ProfileResult) error {
	machine := link.Machine
	if machine == "" {
		machine, _ = os.Hostname()
	}
	q := url.Values{"job": {c.Job}, "machine": {machine}, "proc": {res.Name}, "kind": {c.Name},
		"seconds": {strconv.Itoa(c.Count)}, "instance": {strconv.Itoa(res.Instance)}, "pid": {strconv.Itoa(res.PID)}}
	target, err := profileURL(link.HubURL, q)
	if err != nil {
		return err
	}
	client := &http.Client{}
	if link.CAFile != "" {
		pool, err := common.CAPool(link.CAFile)
		if err != nil {
			return err
		}
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	}
	ctx, cancel := context.WithTimeout(ctx, uploadWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(res.Data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+link.Key)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("upload to the hub failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return fmt.Errorf("the hub refused the profile (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
