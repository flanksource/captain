// The HTTP client captain's API-mode providers send requests with under budget.requestTimeout:
// one that gives a request up when the provider hasn't started answering within the timeout.
package ai

import (
	"net/http"
	"time"
)

// RequestTimeoutClient is an HTTP client that gives a request up when its
// response hasn't started within timeout, as Claude Code's API_TIMEOUT_MS does.
// The bound is on the response's start, not its body, so a long streamed
// answer isn't cut off; and giving up is a transport error, which the Anthropic
// and OpenAI SDKs retry, where their own WithRequestTimeout ends the call.
func RequestTimeoutClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = timeout
	return &http.Client{Transport: transport}
}
