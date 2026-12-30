package runclock_test

import (
	"context"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/runclock"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestRunclock(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "runclock")
}

var _ = Describe("WithTimeout", func() {
	const allowance = 100 * time.Millisecond

	It("ends as a context deadline does", func() {
		ctx, cancel := runclock.WithTimeout(context.Background(), allowance)
		defer cancel()
		deadline, ok := ctx.Deadline()
		Expect(ok).To(BeTrue())
		Expect(deadline).To(BeTemporally("~", time.Now().Add(allowance), allowance))
		Eventually(ctx.Done()).Should(BeClosed())
		Expect(ctx.Err()).To(MatchError(context.DeadlineExceeded))
	})

	It("holds back every deadline while paused, and counts again after", func() {
		outer, cancelOuter := runclock.WithTimeout(context.Background(), allowance)
		defer cancelOuter()
		ctx, cancel := runclock.WithTimeout(outer, allowance)
		defer cancel()
		call, cancelCall := context.WithCancel(ctx)
		defer cancelCall()

		first, second := runclock.Pause(call), runclock.Pause(call)
		first()
		first()
		Consistently(call.Done(), 3*allowance).ShouldNot(BeClosed())
		second()
		Eventually(call.Done()).Should(BeClosed())
		Expect(ctx.Err()).To(MatchError(context.DeadlineExceeded))
	})

	It("still ends when its parent or its caller cancels it while paused", func() {
		parent, cancelParent := context.WithCancel(context.Background())
		ctx, cancel := runclock.WithTimeout(parent, time.Hour)
		defer cancel()
		resume := runclock.Pause(ctx)
		cancelParent()
		Eventually(ctx.Done()).Should(BeClosed())
		Expect(ctx.Err()).To(MatchError(context.Canceled))
		resume()

		own, cancelOwn := runclock.WithTimeout(context.Background(), time.Hour)
		cancelOwn()
		Expect(own.Done()).To(BeClosed())
	})

	It("pauses nothing on a context without one", func() {
		runclock.Pause(context.Background())()
	})
})
