package trace

import (
	"io"
	"net/http"
	"sync"
)

// Transport wraps an http.RoundTripper (nil means http.DefaultTransport) so
// every outbound request made with a request context that carries a trace
// becomes a child span with the method, host and status. The span ends when
// the response body is closed or read to the end. Requests without a trace in
// their context pass through untouched.
func Transport(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	return &transport{base: rt}
}

type transport struct{ base http.RoundTripper }

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Host
	ctx, sp := startKind(req.Context(), "http", "HTTP "+req.Method+" "+host,
		[]Attr{{"http.method", req.Method}, {"http.host", host}})
	if sp == nil {
		return t.base.RoundTrip(req)
	}
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		sp.SetError(err)
		sp.End()
		return resp, err
	}
	sp.SetAttr("http.status", itoa(resp.StatusCode))
	if resp.StatusCode >= 500 {
		sp.SetError(&statusError{resp.StatusCode})
	}
	if _, writable := resp.Body.(io.Writer); writable || resp.Body == nil || resp.Body == http.NoBody {
		sp.End() // an upgraded connection or an empty body: nothing to wait for
		return resp, nil
	}
	resp.Body = &endBody{ReadCloser: resp.Body, sp: sp}
	return resp, nil
}

type statusError struct{ code int }

func (e *statusError) Error() string { return "HTTP " + itoa(e.code) }

type endBody struct {
	io.ReadCloser
	sp   *Span
	once sync.Once
}

func (b *endBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.once.Do(b.sp.End)
	}
	return n, err
}

func (b *endBody) Close() error {
	b.once.Do(b.sp.End)
	return b.ReadCloser.Close()
}
