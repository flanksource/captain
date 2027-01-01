package cli

import (
	"context"
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session/deliver"
	"github.com/flanksource/captain/pkg/session/state"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Codex daemon live sessions", func() {
	It("pages loaded and process-backed threads once and rechecks the queue target on delivery", func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_daemon"})
		db, err := database.Open(ctx, database.WithDSN(handle.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		setCaptainDBForTest(db)
		DeferCleanup(func() { setCaptainDBForTest(nil) })
		previous, discovery, sender := loadedCodexThreads, discoverSessionProcesses, sessionDeliverer
		DeferCleanup(func() { loadedCodexThreads, discoverSessionProcesses, sessionDeliverer = previous, discovery, sender })
		discoverSessionProcesses = func() ([]agentProcess, error) { return nil, nil }
		home := GinkgoT().TempDir()
		create := func() *database.Session {
			s, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
				ProviderSessionID: uuid.NewString(), Source: "codex", HostID: captainHostID(), CWD: home,
			})
			Expect(err).NotTo(HaveOccurred())
			return s
		}
		threadID := uuid.NewString()
		thread, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: threadID, Source: "codex", HostID: "previous-hostname", CWD: home,
			Path: filepath.Join(home, "sessions", "rollout-example-"+threadID+".jsonl"),
		})
		Expect(err).NotTo(HaveOccurred())
		process := create()
		create()
		now := time.Now().UTC()
		Expect(db.UpsertSessionProcess(ctx, database.SessionProcessInput{
			SessionID: process.ID, HostID: captainHostID(), BootID: "boot", PID: 24567,
			ProcessStartedAt: now.Add(-time.Minute), SampledAt: now, Status: "sleeping", Source: "codex",
		})).To(Succeed())
		loaded := map[string]string{thread.ProviderSessionID: home, process.ProviderSessionID: home}
		loadedCodexThreads = func(context.Context) (map[string]string, error) { return loaded, nil }
		options := SessionListOptions{Live: true, All: true, Limit: 1}
		first, err := RunSessionList(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(first.Total).To(Equal(2))
		Expect(first.NextCursor).NotTo(BeEmpty())
		options.Cursor = first.NextCursor
		second, err := RunSessionList(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(second.NextCursor).To(BeEmpty())
		rows := append(first.Sessions, second.Sessions...)
		Expect(rows).To(ConsistOf(
			And(HaveField("Key", thread.ID.String()), HaveField("ID", thread.ProviderSessionID), HaveField("Live.PID", 0), HaveField("Live.Active", true)),
			And(HaveField("Key", process.ID.String()), HaveField("Live.PID", 24567)),
		))
		var calls [][]string
		sessionDeliverer = deliver.Deliverer{Store: state.Store{Dir: home}, Codex: func(_ context.Context, dir string, args ...string) error {
			calls = append(calls, append([]string{dir}, args...))
			return nil
		}}
		request := SessionDeliverOptions{ID: thread.ProviderSessionID, Text: "check"}
		_, err = RunSessionDeliver(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		delete(loaded, thread.ProviderSessionID)
		_, err = RunSessionDeliver(ctx, request)
		Expect(err).To(MatchError(ContainSubstring("no live process")))
		Expect(calls).To(Equal([][]string{{home, "queue", "--thread", thread.ProviderSessionID, "--message=check"}}))
	})
})
