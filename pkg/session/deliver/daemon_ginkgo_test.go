package deliver

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/flanksource/captain/pkg/session/state"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Codex daemon delivery", func() {
	DescribeTable("selects one channel", func(ctx SpecContext, scenario string, channel Channel) {
		home := shortTempDir()
		dir := filepath.Join(home, "app-server-control")
		Expect(os.Mkdir(dir, 0700)).To(Succeed())
		listener, err := net.Listen("unix", filepath.Join(dir, "app-server-control.sock"))
		Expect(err).NotTo(HaveOccurred())
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			conn, err := websocket.Accept(w, r, nil)
			Expect(err).NotTo(HaveOccurred())
			defer conn.CloseNow()
			for {
				var req struct {
					ID     int
					Method string
					Params map[string]any
				}
				if wsjson.Read(r.Context(), conn, &req) != nil {
					return
				}
				reply := map[string]any{"id": req.ID}
				switch req.Method {
				case "initialize":
					reply["result"] = map[string]string{"codexHome": home}
				case "initialized":
					continue
				case "thread/loaded/list":
					reply["result"] = map[string]any{"data": []string{codexThreadID}}
				case "thread/turns/list":
					Expect(req.Params["threadId"]).To(Equal(codexThreadID))
					status := "inProgress"
					if scenario == "idle" {
						status = "completed"
					}
					reply["result"] = map[string]any{"data": []any{map[string]string{"id": "current", "status": status}}}
				case "turn/steer":
					Expect(req.Params).To(Equal(map[string]any{"threadId": codexThreadID, "expectedTurnId": "current", "input": []any{map[string]any{"type": "text", "text": threadText}}}))
					switch scenario {
					case "disconnect":
						return
					case "unsupported":
						reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
					case "ended":
						reply["error"] = map[string]any{"code": -32600, "message": "no active turn to steer"}
					case "changed":
						reply["error"] = map[string]any{"code": -32600, "message": "expected active turn id current, got next"}
					default:
						reply["result"] = map[string]string{"turnId": "current"}
					}
				default:
					Fail(req.Method)
				}
				Expect(wsjson.Write(r.Context(), conn, reply)).To(Succeed())
			}
		})}
		DeferCleanup(server.Close)
		go func() {
			defer GinkgoRecover()
			Expect(server.Serve(listener)).To(MatchError(http.ErrServerClosed))
		}()
		queued := 0
		d := Deliverer{Store: state.Store{Dir: home}, Codex: func(_ context.Context, root string, args ...string) error {
			Expect(root).To(Equal(home))
			Expect(args).To(Equal([]string{"queue", "--thread", codexThreadID, "--message=" + threadText}))
			queued++
			return nil
		}}
		result, err := d.Deliver(ctx, Target{Source: "codex", SessionID: codexThreadID, Environment: map[string]string{EnvCodexHome: home}}, threadText)
		if scenario == "disconnect" {
			Expect(err).To(HaveOccurred())
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(result.Channel).To(Equal(channel))
		if channel == ChannelCodexQueue {
			Expect(queued).To(Equal(1))
		} else {
			Expect(queued).To(BeZero())
		}
	},
		Entry("active", "active", Channel("codex-steer")),
		Entry("idle", "idle", ChannelCodexQueue),
		Entry("unsupported", "unsupported", ChannelCodexQueue),
		Entry("ended", "ended", ChannelCodexQueue),
		Entry("changed", "changed", ChannelCodexQueue),
		Entry("unknown outcome", "disconnect", Channel("")),
	)
})
