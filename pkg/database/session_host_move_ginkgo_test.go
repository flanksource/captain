// Tests that one provider conversation stays one session when the host writing it changes: a
// renamed laptop, a restarted pod, or a run taken over elsewhere.
package database

import (
	"encoding/json"
	"fmt"

	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a session whose host changes", Ordered, func() {
	var db *DB

	BeforeAll(func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_session_host_move"})
		var err error
		db, err = Open(ctx, WithDSN(handle.DSN()), WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })
	})

	transcript := func(providerID, host, path string, messageIDs ...string) IngestTranscriptInput {
		input := IngestTranscriptInput{
			Session: IngestSessionInput{ProviderSessionID: providerID, Source: "claude", HostID: host, Path: path},
			Source:  IngestSourceInput{SourceKind: "claude", Path: path, ParserVersion: 1},
			Turns:   []IngestTurn{{Index: 0, Status: TurnStatusEnded}},
		}
		for i, id := range messageIDs {
			turn := 0
			input.Messages = append(input.Messages, IngestMessage{
				ProviderMessageID: id, Sequence: int64(i + 1), Role: "user", TurnIndex: &turn,
				PartsJSON: json.RawMessage(fmt.Sprintf(`[{"type":"text","text":%q}]`, id)),
			})
		}
		return input
	}
	messageIDs := func(ctx SpecContext, sessionID uuid.UUID) []string {
		var ids []string
		Expect(db.gorm.WithContext(ctx).Raw(
			`SELECT provider_message_id FROM captain_messages WHERE session_id = ? ORDER BY sequence`, sessionID,
		).Scan(&ids).Error).To(Succeed())
		return ids
	}

	It("lets a run adopt the log a monitor filed under another host name", func(ctx SpecContext) {
		providerID := uuid.NewString()
		logged, err := db.IngestTranscript(ctx, transcript(providerID, "old-name", "/logs/"+providerID+".jsonl", "m1"))
		Expect(err).NotTo(HaveOccurred())
		run, err := db.CreateOrGetSession(ctx, CreateSessionInput{ProviderSessionID: providerID, Source: "captain", HostID: "new-name"})
		Expect(err).NotTo(HaveOccurred())

		child, err := db.CreateOrGetSession(ctx, CreateSessionInput{
			ProviderSessionID: providerID, Source: "claude", Provider: "anthropic", HostID: "new-name",
			ParentSessionID: &run.ID, ParentRelation: SessionParentRelationTranscript,
		})

		Expect(err).NotTo(HaveOccurred())
		Expect(child.ID).To(Equal(logged.ID))
		Expect(child.ParentSessionID).To(HaveValue(Equal(run.ID)))
		Expect(child.HostID).To(Equal("old-name"), "a session keeps the host that first recorded it")
	})

	It("ingests a log into the transcript child a run filed under another host name", func(ctx SpecContext) {
		providerID := uuid.NewString()
		run, err := db.CreateOrGetSession(ctx, CreateSessionInput{ProviderSessionID: providerID, Source: "captain", HostID: "new-name"})
		Expect(err).NotTo(HaveOccurred())
		child, err := db.CreateOrGetSession(ctx, CreateSessionInput{
			ProviderSessionID: providerID, Source: "claude", Provider: "anthropic", HostID: "new-name",
			ParentSessionID: &run.ID, ParentRelation: SessionParentRelationTranscript,
		})
		Expect(err).NotTo(HaveOccurred())

		logged, err := db.IngestTranscript(ctx, transcript(providerID, "old-name", "/logs/"+providerID+".jsonl", "m1"))

		Expect(err).NotTo(HaveOccurred())
		Expect(logged.ID).To(Equal(child.ID))
	})

	It("extends one session with the longer copy another host resumed", func(ctx SpecContext) {
		providerID := uuid.NewString()
		first, err := db.IngestTranscript(ctx, transcript(providerID, "pod-a", "/run-1/"+providerID+".jsonl", "m1", "m2"))
		Expect(err).NotTo(HaveOccurred())

		resumed, err := db.IngestTranscript(ctx, transcript(providerID, "pod-b", "/run-2/"+providerID+".jsonl", "m1", "m2", "m3"))

		Expect(err).NotTo(HaveOccurred())
		Expect(resumed.ID).To(Equal(first.ID))
		Expect(messageIDs(ctx, first.ID)).To(Equal([]string{"m1", "m2", "m3"}))
		var turns int64
		Expect(db.gorm.WithContext(ctx).Raw(`SELECT count(*) FROM captain_turns WHERE session_id = ?`, first.ID).Scan(&turns).Error).To(Succeed())
		Expect(turns).To(Equal(int64(1)))
	})

	It("refuses a second copy that diverged, and leaves the session as it was", func(ctx SpecContext) {
		providerID := uuid.NewString()
		firstPath, secondPath := "/run-1/"+providerID+".jsonl", "/run-2/"+providerID+".jsonl"
		first, err := db.IngestTranscript(ctx, transcript(providerID, "pod-a", firstPath, "m1", "mine"))
		Expect(err).NotTo(HaveOccurred())

		diverged := transcript(providerID, "pod-b", secondPath, "m1", "theirs", "m3")
		diverged.Turns = append(diverged.Turns, IngestTurn{Index: 1, Status: TurnStatusEnded})
		_, err = db.IngestTranscript(ctx, diverged)

		Expect(err).To(MatchError(ErrSessionConflict))
		Expect(err).To(MatchError(And(ContainSubstring(firstPath), ContainSubstring(secondPath))))
		Expect(messageIDs(ctx, first.ID)).To(Equal([]string{"m1", "mine"}))
		var turns int64
		Expect(db.gorm.WithContext(ctx).Raw(`SELECT count(*) FROM captain_turns WHERE session_id = ?`, first.ID).Scan(&turns).Error).To(Succeed())
		Expect(turns).To(Equal(int64(1)))
	})

	It("accepts a file rewritten in place with new message IDs, as a take-over does", func(ctx SpecContext) {
		providerID := uuid.NewString()
		path := "/run/" + providerID + ".jsonl"
		first, err := db.IngestTranscript(ctx, transcript(providerID, "pod-a", path, "m1"))
		Expect(err).NotTo(HaveOccurred())

		again, err := db.IngestTranscript(ctx, transcript(providerID, "pod-b", path, "m1-rewritten"))

		Expect(err).NotTo(HaveOccurred())
		Expect(again.ID).To(Equal(first.ID))
	})

})
