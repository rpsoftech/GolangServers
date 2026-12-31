package main

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"time"
)

const kvAttempts = 3

// Variables so tests do not have to wait.
var (
	kvTimeout = 30 * time.Second
	kvPause   = 3 * time.Second
)

// kvRequest calls the key-value server and returns the status and body. The
// server is sometimes slow to answer, so a failed call, a 429 or a 5xx is
// tried again, kvAttempts times in all. Repeating a write is safe: it stores
// the same entry under the same key. The last answer is returned as it is.
func kvRequest(method, url string, data []byte, token string) (int, []byte, error) {
	for attempt := 1; ; attempt++ {
		status, body, err := kvRequestOnce(method, url, data, token)
		retry := err != nil || status == http.StatusTooManyRequests || status >= 500
		if !retry || attempt == kvAttempts {
			return status, body, err
		}
		if err != nil {
			log.Printf("⚠️ key-value try %d of %d failed: %v", attempt, kvAttempts, err)
		} else {
			log.Printf("⚠️ key-value try %d of %d failed: %s %s: HTTP %d", attempt, kvAttempts, method, url, status)
		}
		time.Sleep(time.Duration(attempt) * kvPause)
	}
}

func kvRequestOnce(method, url string, data []byte, token string) (int, []byte, error) {
	req, err := http.NewRequest(method, url, bytes.NewReader(data))
	if err != nil {
		return 0, nil, err
	}
	setCommonHeaders(req)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: kvTimeout}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, body, nil
}
