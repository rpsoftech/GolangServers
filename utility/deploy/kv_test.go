package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestKVRequestRetries(t *testing.T) {
	oldTimeout, oldPause := kvTimeout, kvPause
	kvTimeout, kvPause = 200*time.Millisecond, time.Millisecond
	t.Cleanup(func() { kvTimeout, kvPause = oldTimeout, oldPause })

	const hang = 0 // no answer until the client gives up
	tests := []struct {
		name       string
		answers    []int // the last one repeats
		wantCalls  int32
		wantStatus int
		wantErr    bool
	}{
		{"first try works", []int{200}, 1, 200, false},
		{"timeout, then works", []int{hang, 200}, 2, 200, false},
		{"two server errors, then works", []int{503, 500, 200}, 3, 200, false},
		{"too many requests, then works", []int{429, 200}, 2, 200, false},
		{"never answers", []int{hang}, 3, 0, true},
		{"always a server error", []int{502}, 3, 502, false},
		{"not found is an answer", []int{404}, 1, 404, false},
		{"refused token is an answer", []int{401}, 1, 401, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := int(calls.Add(1))
				body, _ := io.ReadAll(r.Body)
				if string(body) != `{"version":7}` {
					t.Errorf("call %d: body = %q", n, body)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
					t.Errorf("call %d: Authorization = %q", n, got)
				}
				status := tt.answers[min(n, len(tt.answers))-1]
				if status == hang {
					<-r.Context().Done()
					return
				}
				w.WriteHeader(status)
			}))
			defer srv.Close()

			status, _, err := kvRequest(http.MethodPost, srv.URL, []byte(`{"version":7}`), "test-token")
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if status != tt.wantStatus {
				t.Errorf("status = %d, want %d", status, tt.wantStatus)
			}
			if got := calls.Load(); got != tt.wantCalls {
				t.Errorf("calls = %d, want %d", got, tt.wantCalls)
			}
		})
	}
}
