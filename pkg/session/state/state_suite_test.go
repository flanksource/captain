package state

import (
	"fmt"
	"os"
	"strconv"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// helperEnv makes the test binary act as a second writer process, so the
// flock test exercises a real cross-process race rather than goroutines.
const helperEnv = "SESSION_STATE_HELPER"

func TestMain(m *testing.M) {
	if dir := os.Getenv(helperEnv); dir != "" {
		os.Exit(runHelper(dir))
	}
	os.Exit(m.Run())
}

func runHelper(dir string) int {
	count, err := strconv.Atoi(os.Getenv("SESSION_STATE_HELPER_COUNT"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	store := Store{Dir: dir}
	for range count {
		if _, err := store.Update(os.Getenv("SESSION_STATE_HELPER_ID"), incrementTurns); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return 0
}

func incrementTurns(s *State) error {
	if s.Turns == nil {
		s.Turns = &Turns{}
	}
	s.Turns.Count++
	return nil
}

func TestSessionState(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Session State")
}
