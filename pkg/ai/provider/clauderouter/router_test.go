package clauderouter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/flanksource/captain/pkg/api/registry"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRouter(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "SubQ router") }
func containAll(parts ...string) types.GomegaMatcher {
	var matchers []types.GomegaMatcher
	for _, p := range parts {
		matchers = append(matchers, ContainSubstring(p))
	}
	return And(matchers...)
}

var _ = Describe("SubQ router", func() {
	It("sends Savant's native high effort for a medium selector", func() {
		model, err := registry.ResolveModel(registry.Model{Name: "cli:subq:medium"})
		Expect(err).NotTo(HaveOccurred())
		var req request
		Expect(json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"answer"}]}`), &req)).To(Succeed())
		body, err := translate(req, Config{Model: model.Name, Effort: string(model.Effort)})
		Expect(err).NotTo(HaveOccurred())
		Expect(body).To(MatchJSON(`{"model":"subq-savant-latest","stream":false,"messages":[{"role":"user","content":"answer"}],"reasoning_effort":"high"}`))
	})

	It("preserves tool correlation, errors and images while pinning the upstream model", func() {
		var req request
		Expect(json.Unmarshal([]byte(`{"model":"haiku","system":[{"type":"text","text":"instructions"}],"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"read1","name":"Read","input":{"path":"test"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"read1","is_error":true,"content":"missing"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YQ=="}}]}],"tools":[{"name":"Read","input_schema":{"type":"object"}}]}`), &req)).To(Succeed())
		body, err := translate(req, Config{Model: "savant", Effort: "max"})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(containAll(`"model":"savant"`, `"reasoning_effort":"max"`, `"tool_call_id":"read1"`, "instructions", "missing", "data:image/png;base64,YQ==", `"parameters":{"type":"object"}`))
	})
	It("translates JSON schema output and MCP definitions without forwarding Claude cache hints", func() {
		var req request
		Expect(json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"answer"}],"tools":[{"name":"mcp__example__read","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],"output_config":{"effort":"low","format":{"type":"json_schema","schema":{"type":"object"}}}}`), &req)).To(Succeed())
		body, err := translate(req, Config{Model: "savant"})
		Expect(err).NotTo(HaveOccurred())
		Expect(body).To(MatchJSON(`{"model":"savant","stream":false,"messages":[{"role":"user","content":"answer"}],"reasoning_effort":"low","tools":[{"type":"function","function":{"name":"mcp__example__read","description":"","parameters":{"type":"object"}}}],"response_format":{"type":"json_schema","json_schema":{"name":"result","strict":true,"schema":{"type":"object"}}}}`))
	})
	It("maps fragmented tool arguments and late usage", func() {
		var body bytes.Buffer
		for _, chunk := range []string{
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"Read","arguments":"{"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}},{"index":1,"id":"b","function":{"name":"List","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":8,"completion_tokens":4}}`, "[DONE]"} {
			fmt.Fprintf(&body, "data: %s\n\n", chunk)
		}
		w := httptest.NewRecorder()
		Expect(stream(w, &body, "savant")).To(Succeed())
		Expect(w.Body.String()).To(containAll("message_start", "input_json_delta", `"name":"Read"`, `"name":"List"`, `"stop_reason":"tool_use"`, `"output_tokens":4`, "message_stop"))
	})
	It("rejects incomplete streams", func() {
		Expect(stream(httptest.NewRecorder(), strings.NewReader("data: {\"choices\":[]}\n\n"), "savant")).To(HaveOccurred())
	})
	It("requires the per-run token and rejects forced tool selection locally", func() {
		r := &router{token: "local"}
		for _, token := range []string{"invalid", "local"} {
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"messages":[{"role":"user","content":"hello"}],"tool_choice":{"type":"any"}}`))
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if token == "local" {
				Expect(w.Code).To(Equal(400))
			} else {
				Expect(w.Code).To(Equal(401))
			}
		}
	})
})
