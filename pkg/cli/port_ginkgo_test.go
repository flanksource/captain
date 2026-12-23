package cli

import (
	"context"
	"errors"
	"strconv"
	"syscall"

	"github.com/flanksource/clicky"
	clickyprocess "github.com/flanksource/clicky/process"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
)

var _ = Describe("port kill", func() {
	const port = 3000
	listener := clickyprocess.Search{Holders: []clickyprocess.Holder{{Process: clickyprocess.Process{PID: 999999, Name: "node"}}}}
	hidden := clickyprocess.Search{Unreadable: []clickyprocess.Process{{PID: 1}, {PID: 2}}}

	type answer struct {
		found clickyprocess.Search
		err   error
	}
	var killed []int

	// answers are what each search for the port's listeners finds, in turn.
	run := func(answers ...answer) (any, error) {
		originalFind, originalKill, originalWait := findListeners, killPID, portReleaseWait
		DeferCleanup(func() { findListeners, killPID, portReleaseWait = originalFind, originalKill, originalWait })
		killed, portReleaseWait = nil, 0
		findListeners = func(_ context.Context, asked int) (clickyprocess.Search, error) {
			Expect(asked).To(Equal(port))
			Expect(answers).NotTo(BeEmpty(), "searched more often than expected")
			next := answers[0]
			answers = answers[1:]
			return next.found, next.err
		}
		killPID = func(pid int, signal syscall.Signal) error {
			Expect(signal).To(Equal(syscall.SIGKILL))
			killed = append(killed, pid)
			return nil
		}
		return RunPortKill(context.Background(), PortKillOptions{Port: strconv.Itoa(port)})
	}

	It("kills the listener and reports the port free, whatever else is hidden", func() {
		result, err := run(answer{found: listener}, answer{found: hidden})
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(PortKillResult{Port: port, PID: 999999, Process: "node", Killed: true}))
		Expect(killed).To(Equal([]int{999999}))
	})

	DescribeTable("kills nothing without a confirmed listener", func(first answer, message string) {
		_, err := run(first)
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(killed).To(BeEmpty())
	},
		Entry("nobody listens", answer{}, "no process found on port 3000"),
		Entry("the listener may be hidden", answer{found: hidden}, "2 processes of other users could not be checked: retry with sudo"),
		Entry("the search fails", answer{err: errors.New("process table unavailable")}, "process table unavailable"),
	)

	DescribeTable("refuses what is no port", func(port string) {
		_, err := RunPortKill(context.Background(), PortKillOptions{Port: port})
		Expect(err).To(MatchError(ContainSubstring("is not a TCP port number")))
	}, Entry("none", ""), Entry("zero", "0"), Entry("too high", "65536"), Entry("a name", "http"))

	It("reads the port from the command line", func() {
		parent := &cobra.Command{Use: "port", SilenceErrors: true, SilenceUsage: true}
		clicky.AddNamedCommandWithContext("kill", parent, PortKillOptions{}, RunPortKill)
		original := findListeners
		DeferCleanup(func() { findListeners = original })
		var asked int
		findListeners = func(_ context.Context, port int) (clickyprocess.Search, error) {
			asked = port
			return clickyprocess.Search{}, nil
		}
		parent.SetArgs([]string{"kill", "3000"})
		Expect(parent.Execute()).To(MatchError(ContainSubstring("no process found on port 3000")))
		Expect(asked).To(Equal(port))
	})

	DescribeTable("does not call the port free unless it is", func(second answer, message string) {
		_, err := run(answer{found: listener}, second)
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("someone still listens", answer{found: listener}, "still bound by PID 999999"),
		Entry("the check fails", answer{err: errors.New("process table unavailable")}, "cannot tell whether port 3000 is free"),
	)
})
