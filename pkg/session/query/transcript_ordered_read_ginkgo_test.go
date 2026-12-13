package query

import (
	"context"
	"fmt"

	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/cache/ordered"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("NDJSON transcript pages", func() {
	const partition = "transcript"

	newSource := func(ctx context.Context, ids ...string) ordered.Source[session.Message] {
		GinkgoHelper()
		const kind = "session_transcript"
		backend, err := ndjson.New(ndjson.Options{
			Dir: GinkgoT().TempDir(), MaxBytes: 1 << 20, KeepStreams: 1,
			Schema: func(string) (recordstore.KindSchema, error) {
				return recordstore.KindSchema{Kind: kind, Columns: []query.ColumnDef{
					{Name: "id", Type: query.ColumnTypeString},
					{Name: "role", Type: query.ColumnTypeString},
					{Name: "parts", Type: query.ColumnTypeJSON},
				}}, nil
			},
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(backend.Close)
		rows := make([]recordstore.Row, 0, len(ids))
		for position, id := range ids {
			rows = append(rows, recordstore.Row{
				"id": id, "role": "assistant", "parts": []map[string]any{{"type": "text", "text": fmt.Sprint(position + 1)}},
			})
		}
		_, err = backend.Append(ctx, partition, kind, rows)
		Expect(err).NotTo(HaveOccurred())
		source, err := TranscriptRecordSource(backend)
		Expect(err).NotTo(HaveOccurred())
		return source
	}

	It("reports earlier history when the latest page coalesces a repeated ID", func(ctx SpecContext) {
		source := newSource(ctx, "oldest", "older", "previous", "edited", "recent", "edited")
		messages, total, err := orderedTranscriptWindow(ctx, source, partition, TranscriptWindowOptions{Tail: 3})
		Expect(err).NotTo(HaveOccurred())
		Expect(transcriptMessageIDs(messages)).To(Equal([]string{"previous", "recent", "edited"}))
		Expect(messages[2].Parts[0].Text).To(Equal("6"))
		Expect(total).To(Equal(5))
	})

	It("skips superseded IDs found while resolving a cursor across newer pages", func(ctx SpecContext) {
		ids := []string{"oldest", "edited", "anchor"}
		for i := range ordered.MaxPageSize {
			ids = append(ids, fmt.Sprintf("newer-%d", i))
		}
		source := newSource(ctx, append(ids, "edited")...)
		messages, _, err := orderedTranscriptWindow(ctx, source, partition, TranscriptWindowOptions{Before: "anchor", Limit: 1})
		Expect(err).NotTo(HaveOccurred())
		Expect(transcriptMessageIDs(messages)).To(Equal([]string{"oldest"}))
		older, _, err := orderedTranscriptWindow(ctx, source, partition, TranscriptWindowOptions{Before: messages[0].ID, Limit: 1})
		Expect(err).NotTo(HaveOccurred())
		Expect(older).To(BeEmpty())
	})

	It("exports a full transcript with each ID at its latest position", func(ctx SpecContext) {
		ids := []string{"oldest", "edited"}
		for i := range ordered.MaxPageSize {
			ids = append(ids, fmt.Sprintf("message-%d", i))
		}
		ids = append(ids, "edited")
		source := newSource(ctx, ids...)
		messages, total, err := orderedTranscriptWindow(ctx, source, partition, TranscriptWindowOptions{})
		Expect(err).NotTo(HaveOccurred())
		want := append([]string{ids[0]}, ids[2:]...)
		Expect(transcriptMessageIDs(messages)).To(Equal(want))
		Expect(messages[len(messages)-1].Parts[0].Text).To(Equal(fmt.Sprint(len(ids))))
		Expect(total).To(Equal(len(want)))
	})
})

func transcriptMessageIDs(messages []session.Message) []string {
	ids := make([]string, len(messages))
	for i, message := range messages {
		ids[i] = message.ID
	}
	return ids
}
