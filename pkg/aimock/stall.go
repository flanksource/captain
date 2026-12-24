// ABOUTME: A server in front of a mock that holds the first request open until its client gives it up.
// ABOUTME: It shows a client's per-request timeout giving up a request the provider never answers.

package aimock

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
)

// StallingProxy forwards to a mock every request but the first, which it holds
// open, unanswered, until the client gives it up.
type StallingProxy struct {
	server   *httptest.Server
	requests atomic.Int32
	closed   chan struct{}
}

// StallFirstRequest starts a StallingProxy in front of the server rooted at
// rootURL. Point the client at URL() with the mock's path suffix.
func StallFirstRequest(rootURL string) (*StallingProxy, error) {
	target, err := url.Parse(rootURL)
	if err != nil {
		return nil, fmt.Errorf("stalling proxy target %q: %w", rootURL, err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	proxy := &StallingProxy{closed: make(chan struct{})}
	proxy.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if proxy.requests.Add(1) == 1 {
			select {
			case <-r.Context().Done():
			case <-proxy.closed:
			}
			return
		}
		forward.ServeHTTP(w, r)
	}))
	return proxy, nil
}

// URL is the proxy's root, e.g. http://127.0.0.1:54321.
func (p *StallingProxy) URL() string { return p.server.URL }

// Requests counts the requests the proxy has received, the stalled one included.
func (p *StallingProxy) Requests() int { return int(p.requests.Load()) }

// Close stops the proxy, letting go of a request it still holds.
func (p *StallingProxy) Close() {
	close(p.closed)
	p.server.Close()
}
