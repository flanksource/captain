package cli

import (
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/clicky/cache/ordered"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/sqlite"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Captain transcript source configuration", func() {
	DescribeTable("reads the last keyed record revision from an existing store",
		func(ctx SpecContext, kind string) {
			var writer recordstore.Backend
			var err error
			path := GinkgoT().TempDir()
			if kind == "sqlite" {
				path = filepath.Join(path, "sessions.sqlite")
				writer, err = sqlite.Open(sqlite.Options{Path: path, Schema: sessionTranscriptSchema, SweepInterval: time.Hour})
			} else {
				writer, err = ndjson.New(ndjson.Options{Dir: path, Schema: appendTranscriptSchema, MaxBytes: 1 << 20, KeepStreams: 2})
			}
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(writer.Close)
			partition := uuid.NewString()
			const entryID = "message-id"
			for _, body := range []string{"original message", "enriched message"} {
				_, err = writer.Append(ctx, partition, sessionTranscriptKind, []recordstore.Row{{
					"id": entryID, "role": "assistant", "parts": []map[string]any{{"type": "text", "text": body}},
				}})
				Expect(err).NotTo(HaveOccurred())
			}
			GinkgoT().Setenv(transcriptSourceEnv, kind)
			GinkgoT().Setenv(transcriptPathEnv, path)
			GinkgoT().Setenv(transcriptLookbackEnv, "17")
			options, closer, err := OpenSessionTranscript()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(closer.Close)
			Expect(options.Lookback).To(Equal(17))
			page, err := options.Source.Read(ctx, ordered.ReadRequest{Partition: partition, Limit: 10})
			Expect(err).NotTo(HaveOccurred())
			Expect(page.Rows).To(HaveLen(1))
			Expect(page.Rows[0].Value.ID).To(Equal(entryID))
			Expect(page.Rows[0].Value.Parts[0].Text).To(Equal("enriched message"))
		},
		Entry("SQLite", "sqlite"),
		Entry("NDJSON", "ndjson"),
	)

	It("exports the latest configured NDJSON revision from sessions get --limit 0", func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_transcript_export"})
		db, err := database.Open(ctx, database.WithDSN(handle.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		setCaptainDBForTest(db)
		DeferCleanup(func() {
			setCaptainDBForTest(nil)
			Expect(db.Close()).To(Succeed())
		})
		stored, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{Source: "aichat", Provider: "captain", HostID: captainHostID()})
		Expect(err).NotTo(HaveOccurred())
		path := GinkgoT().TempDir()
		writer, err := ndjson.New(ndjson.Options{Dir: path, Schema: appendTranscriptSchema, MaxBytes: 1 << 20, KeepStreams: 1})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(writer.Close)
		for _, body := range []string{"before edit", "after edit"} {
			_, err = writer.Append(ctx, stored.ID.String(), sessionTranscriptKind, []recordstore.Row{{
				"id": "edited", "role": "assistant", "parts": []map[string]any{{"type": "text", "text": body}},
			}})
			Expect(err).NotTo(HaveOccurred())
		}
		GinkgoT().Setenv(transcriptSourceEnv, "ndjson")
		GinkgoT().Setenv(transcriptPathEnv, path)
		result, err := RunSessionGet(ctx, SessionGetOptions{ID: stored.ID.String(), Limit: 0, Primary: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Sessions).To(HaveLen(1))
		Expect(result.Sessions[0].Detail.Messages).To(HaveLen(1))
		Expect(result.Sessions[0].Detail.Messages[0].Parts[0].Text).To(Equal("after edit"))
	})
})

func appendTranscriptSchema(kind string) (recordstore.KindSchema, error) {
	schema, err := sessionTranscriptSchema(kind)
	schema.Options = recordstore.KindOptions{}
	return schema, err
}
