package state

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Inbox", func() {
	var store Store

	BeforeEach(func() {
		store = Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
	})

	enqueue := func(text string) Message {
		message, err := store.Enqueue(sessionID, Message{From: "captain", Text: text})
		Expect(err).NotTo(HaveOccurred())
		return message
	}

	It("assigns time-ordered ids and lists queued messages oldest first", func() {
		first := enqueue("first")
		second := enqueue("second")
		Expect(first.ID).NotTo(BeEmpty())
		Expect(second.ID > first.ID).To(BeTrue(), "%s should sort after %s", second.ID, first.ID)
		Expect(first.CreatedAt.IsZero()).To(BeFalse())

		messages, err := store.Messages(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages).To(HaveLen(2))
		Expect([]string{messages[0].Text, messages[1].Text}).To(Equal([]string{"first", "second"}))
		Expect([]MessageState{messages[0].State, messages[1].State}).To(Equal([]MessageState{MessageQueued, MessageQueued}))
	})

	It("keeps caller metadata and reply references", func() {
		saved, err := store.Enqueue(sessionID, Message{
			From: "gavel", Text: "fix the review comment", ReplyTo: "parent-id",
			Metadata: map[string]json.RawMessage{"gavel": json.RawMessage(`{"thread":"e7d54364"}`)},
		})
		Expect(err).NotTo(HaveOccurred())
		messages, err := store.Messages(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages).To(HaveLen(1))
		Expect(messages[0].ID).To(Equal(saved.ID))
		Expect(messages[0].ReplyTo).To(Equal("parent-id"))
		Expect(messages[0].Metadata["gavel"]).To(MatchJSON(`{"thread":"e7d54364"}`))
	})

	It("claims all queued messages once, recording the channel that carried them", func() {
		enqueue("first")
		enqueue("second")

		claimed, err := store.ClaimPending(sessionID, ChannelHookContext)
		Expect(err).NotTo(HaveOccurred())
		Expect(claimed).To(HaveLen(2))
		Expect(claimed[0].Text).To(Equal("first"))
		Expect(claimed[0].State).To(Equal(MessageDelivered))
		Expect(claimed[0].Delivery.Channel).To(Equal(ChannelHookContext))

		again, err := store.ClaimPending(sessionID, ChannelHookContext)
		Expect(err).NotTo(HaveOccurred())
		Expect(again).To(BeEmpty())
	})

	It("lets exactly one of many concurrent claimers win each message", func() {
		const messages = 20
		for range messages {
			enqueue("payload")
		}
		var claimedTotal atomic.Int64
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				defer GinkgoRecover()
				claimed, err := store.ClaimPending(sessionID, ChannelWaiter)
				Expect(err).NotTo(HaveOccurred())
				claimedTotal.Add(int64(len(claimed)))
			})
		}
		wg.Wait()
		Expect(claimedTotal.Load()).To(Equal(int64(messages)))
	})

	It("claims one specific message so a push and the waiter cannot both deliver it", func() {
		message := enqueue("direct")

		claimed, won, err := store.Claim(sessionID, message.ID, ChannelClaudeSocket)
		Expect(err).NotTo(HaveOccurred())
		Expect(won).To(BeTrue())
		Expect(claimed.Delivery.Channel).To(Equal(ChannelClaudeSocket))

		_, wonAgain, err := store.Claim(sessionID, message.ID, ChannelWaiter)
		Expect(err).NotTo(HaveOccurred())
		Expect(wonAgain).To(BeFalse())
	})

	It("returns a released claim to the queue for the next consumer", func() {
		message := enqueue("retry me")
		_, won, err := store.Claim(sessionID, message.ID, ChannelClaudeSocket)
		Expect(err).NotTo(HaveOccurred())
		Expect(won).To(BeTrue())

		Expect(store.Release(sessionID, message.ID)).To(Succeed())

		claimed, err := store.ClaimPending(sessionID, ChannelWaiter)
		Expect(err).NotTo(HaveOccurred())
		Expect(claimed).To(HaveLen(1))
		Expect(claimed[0].Delivery.Channel).To(Equal(ChannelWaiter))
	})

	It("marks a delivered message read and reports it as read", func() {
		message := enqueue("read me")
		_, _, err := store.Claim(sessionID, message.ID, ChannelClaudeSocket)
		Expect(err).NotTo(HaveOccurred())

		Expect(store.MarkRead(sessionID, message.ID)).To(Succeed())

		messages, err := store.Messages(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages).To(HaveLen(1))
		Expect(messages[0].State).To(Equal(MessageRead))
		Expect(messages[0].ReadAt).NotTo(BeNil())
		Expect(messages[0].Delivery.Channel).To(Equal(ChannelClaudeSocket))
	})

	It("marks a message read straight from the queue when the agent saw it another way", func() {
		message := enqueue("seen in transcript")
		Expect(store.MarkRead(sessionID, message.ID)).To(Succeed())
		messages, err := store.Messages(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages[0].State).To(Equal(MessageRead))
	})

	It("treats marking an already-read message read again as done", func() {
		message := enqueue("seen twice")
		Expect(store.MarkRead(sessionID, message.ID)).To(Succeed())
		Expect(store.MarkRead(sessionID, message.ID)).To(Succeed())
	})

	It("fails loudly when marking an unknown message read", func() {
		Expect(store.MarkRead(sessionID, "0000000000000000deadbeef")).To(MatchError(ContainSubstring("not found")))
	})

	It("rejects message ids that are not a single safe path element", func() {
		_, _, err := store.Claim(sessionID, "../escape", ChannelWaiter)
		Expect(err).To(MatchError(ContainSubstring("invalid message id")))
	})

	It("rejects an empty message", func() {
		_, err := store.Enqueue(sessionID, Message{From: "captain"})
		Expect(err).To(MatchError(ContainSubstring("message text is required")))
	})
})
