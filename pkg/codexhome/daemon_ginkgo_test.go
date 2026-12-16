package codexhome

import (
	"encoding/json"
	"net"
	"net/http"
	"os"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Codex daemon discovery", func() {
	BeforeEach(func() {
		GinkgoT().Chdir(GinkgoT().TempDir())
		GinkgoT().Setenv("CODEX_HOME", ".")
	})

	It("ignores absent sockets", func(ctx SpecContext) {
		Expect(LoadedThreads(ctx)).To(BeEmpty())
	})

	serve := func(pages ...string) {
		Expect(os.Mkdir("app-server-control", 0700)).To(Succeed())
		listener, err := net.Listen("unix", "app-server-control/app-server-control.sock")
		Expect(err).NotTo(HaveOccurred())
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			conn, err := websocket.Accept(w, r, nil)
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = conn.CloseNow() }()
			request := func(method string) int {
				var frame struct {
					ID     int
					Method string
					Params struct{ Cursor string }
				}
				Expect(wsjson.Read(r.Context(), conn, &frame)).To(Succeed())
				Expect(frame.Method).To(Equal(method))
				if frame.ID == 3 {
					Expect(frame.Params.Cursor).To(Equal("next"))
				}
				return frame.ID
			}
			reply := func(id int, result string) {
				Expect(wsjson.Write(r.Context(), conn, map[string]any{"id": id, "result": json.RawMessage(result)})).To(Succeed())
			}
			reply(request("initialize"), `{"codexHome":"."}`)
			request("initialized")
			for _, page := range pages {
				reply(request("thread/loaded/list"), page)
			}
			_, _, _ = conn.Read(r.Context())
		})}
		DeferCleanup(server.Close)
		go func() {
			defer GinkgoRecover()
			Expect(server.Serve(listener)).To(MatchError(http.ErrServerClosed))
		}()
	}

	It("reads every page from a shared socket and deduplicates threads", func(ctx SpecContext) {
		a, b := uuid.NewString(), uuid.NewString()
		serve(`{"data":["`+a+`"],"nextCursor":"next"}`, `{"data":["`+a+`","`+b+`"],"nextCursor":null}`)
		Expect(LoadedThreads(ctx)).To(Equal(map[string]string{a: ".", b: "."}))
	})

	It("rejects an invalid page instead of returning partial results", func(ctx SpecContext) {
		serve(`{"data":[],"nextCursor":"next"}`, `{}`)
		_, err := LoadedThreads(ctx)
		Expect(err).To(MatchError(ContainSubstring("thread/loaded/list")))
	})

	It("fails when the daemon disconnects after initialization", func(ctx SpecContext) {
		serve()
		_, err := LoadedThreads(ctx)
		Expect(err).To(MatchError(ContainSubstring("client closed")))
	})

	It("rejects repeated cursors", func(ctx SpecContext) {
		page := `{"data":[],"nextCursor":"next"}`
		serve(page, page)
		_, err := LoadedThreads(ctx)
		Expect(err).To(MatchError(ContainSubstring("repeated cursor")))
	})
})
