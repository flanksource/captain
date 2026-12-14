package state

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const sessionID = "1949a75e-5bf6-4ece-b053-e569d76fccd9"

var _ = Describe("Store", func() {
	var store Store

	BeforeEach(func() {
		store = Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
	})

	It("reports a session with no state file as not existing", func() {
		_, err := store.Load(sessionID)
		Expect(errors.Is(err, os.ErrNotExist)).To(BeTrue(), "%v", err)
	})

	It("creates the state file with private permissions and stamps its identity and times", func() {
		before := time.Now()
		saved, err := store.Update(sessionID, func(s *State) error {
			s.Provider = "claude"
			s.Messaging = &Messaging{Socket: "/tmp/claude.sock", Token: "secret"}
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(saved.SessionID).To(Equal(sessionID))
		Expect(saved.Version).To(Equal(SchemaVersion))
		Expect(saved.StartedAt).To(BeTemporally(">=", before))
		Expect(saved.UpdatedAt).To(BeTemporally(">=", saved.StartedAt))

		dirInfo, err := os.Stat(store.Dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(dirInfo.Mode().Perm()).To(Equal(os.FileMode(0o700)))
		fileInfo, err := os.Stat(filepath.Join(store.Dir, sessionID+".json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(fileInfo.Mode().Perm()).To(Equal(os.FileMode(0o600)))

		loaded, err := store.Load(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Messaging).To(Equal(&Messaging{Socket: "/tmp/claude.sock", Token: "secret"}))
	})

	It("keeps StartedAt across updates while advancing UpdatedAt", func() {
		first, err := store.Update(sessionID, func(*State) error { return nil })
		Expect(err).NotTo(HaveOccurred())
		second, err := store.Update(sessionID, func(*State) error { return nil })
		Expect(err).NotTo(HaveOccurred())
		Expect(second.StartedAt).To(BeTemporally("==", first.StartedAt))
		Expect(second.UpdatedAt).To(BeTemporally(">=", first.UpdatedAt))
	})

	It("leaves sections owned by other writers untouched", func() {
		_, err := store.Update(sessionID, func(s *State) error {
			s.PromptSpec = json.RawMessage(`{"prompt":"review.prompt","model":"opus"}`)
			s.Metadata = map[string]json.RawMessage{"gavel": json.RawMessage(`{"threads":["e7d54364"]}`)}
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		_, err = store.Update(sessionID, func(s *State) error {
			s.Process = &Process{PID: 2887}
			return nil
		})
		Expect(err).NotTo(HaveOccurred())

		loaded, err := store.Load(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Process).To(Equal(&Process{PID: 2887}))
		Expect(loaded.PromptSpec).To(MatchJSON(`{"prompt":"review.prompt","model":"opus"}`))
		Expect(loaded.Metadata["gavel"]).To(MatchJSON(`{"threads":["e7d54364"]}`))
	})

	It("does not write when the update function fails", func() {
		failure := errors.New("refused")
		_, err := store.Update(sessionID, func(*State) error { return failure })
		Expect(err).To(MatchError(failure))
		_, err = store.Load(sessionID)
		Expect(errors.Is(err, os.ErrNotExist)).To(BeTrue(), "%v", err)
	})

	It("adds to an existing state file but creates none with UpdateExisting", func() {
		_, exists, err := store.UpdateExisting(sessionID, func(s *State) error {
			s.Title = "launched"
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(exists).To(BeFalse())
		_, err = store.Load(sessionID)
		Expect(errors.Is(err, os.ErrNotExist)).To(BeTrue(), "%v", err)
		_, err = os.Stat(store.Dir)
		Expect(errors.Is(err, os.ErrNotExist)).To(BeTrue(), "a skipped update leaves no lock or directory behind: %v", err)

		_, err = store.Update(sessionID, func(s *State) error { s.Provider = "claude"; return nil })
		Expect(err).NotTo(HaveOccurred())
		saved, exists, err := store.UpdateExisting(sessionID, func(s *State) error {
			s.Title = "launched"
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(exists).To(BeTrue())
		Expect([]string{saved.Provider, saved.Title}).To(Equal([]string{"claude", "launched"}))
	})

	DescribeTable("rejects session ids that are not a single safe path element",
		func(id string) {
			_, err := store.Update(id, func(*State) error { return nil })
			Expect(err).To(MatchError(ContainSubstring("invalid session id")))
			_, err = store.Load(id)
			Expect(err).To(MatchError(ContainSubstring("invalid session id")))
		},
		Entry("empty", ""),
		Entry("parent traversal", ".."),
		Entry("nested path", "a/b"),
		Entry("hidden file", ".state"),
	)

	It("serialises concurrent writers across goroutines and processes", func() {
		const perWriter = 25
		var wg sync.WaitGroup
		errs := make(chan error, 2*perWriter)
		for range 2 {
			wg.Go(func() {
				for range perWriter {
					if _, err := store.Update(sessionID, incrementTurns); err != nil {
						errs <- err
					}
				}
			})
		}
		helper := exec.Command(os.Args[0])
		helper.Env = append(os.Environ(),
			helperEnv+"="+store.Dir,
			"SESSION_STATE_HELPER_ID="+sessionID,
			"SESSION_STATE_HELPER_COUNT="+strconv.Itoa(perWriter),
		)
		output, helperErr := helper.CombinedOutput()
		wg.Wait()
		close(errs)
		Expect(helperErr).NotTo(HaveOccurred(), string(output))
		for err := range errs {
			Expect(err).NotTo(HaveOccurred())
		}

		loaded, err := store.Load(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Turns.Count).To(Equal(3 * perWriter))
	})
})

var _ = Describe("Reap", func() {
	var store Store

	BeforeEach(func() {
		store = Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
	})

	write := func(id string, process *Process, age time.Duration) {
		_, err := store.Update(id, func(s *State) error {
			s.Process = process
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		_, err = store.Enqueue(id, Message{From: "captain", Text: "hi"})
		Expect(err).NotTo(HaveOccurred())
		stale := time.Now().Add(-age)
		Expect(os.Chtimes(filepath.Join(store.Dir, id+".json"), stale, stale)).To(Succeed())
	}

	It("removes the files of sessions whose process is gone and that went quiet before the cutoff", func() {
		self, err := CurrentProcess(os.Getpid())
		Expect(err).NotTo(HaveOccurred())
		exited := exec.Command("true")
		Expect(exited.Run()).To(Succeed())
		gone := &Process{PID: exited.Process.Pid, StartedAt: time.Now()}
		write("old-dead", gone, 48*time.Hour)
		write("recent-dead", gone, time.Minute)
		write("old-live", &self, 48*time.Hour)

		reaped, err := store.Reap(24 * time.Hour)

		Expect(err).NotTo(HaveOccurred())
		Expect(reaped).To(Equal([]string{"old-dead"}))
		entries, err := os.ReadDir(store.Dir)
		Expect(err).NotTo(HaveOccurred())
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		Expect(names).To(ConsistOf(
			"old-live.json", "old-live.lock", "old-live.inbox",
			"recent-dead.json", "recent-dead.lock", "recent-dead.inbox",
		))
	})

	It("removes lock files left without a state file once they are older than the cutoff", func() {
		Expect(os.MkdirAll(store.Dir, 0o700)).To(Succeed())
		stale := time.Now().Add(-48 * time.Hour)
		for _, name := range []string{"orphan-old.lock", "orphan-recent.lock"} {
			Expect(os.WriteFile(filepath.Join(store.Dir, name), nil, 0o600)).To(Succeed())
		}
		Expect(os.Chtimes(filepath.Join(store.Dir, "orphan-old.lock"), stale, stale)).To(Succeed())

		_, err := store.Reap(24 * time.Hour)

		Expect(err).NotTo(HaveOccurred())
		entries, err := os.ReadDir(store.Dir)
		Expect(err).NotTo(HaveOccurred())
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		Expect(names).To(ConsistOf("orphan-recent.lock"))
	})

	It("reaps nothing from a store that does not exist yet", func() {
		reaped, err := store.Reap(time.Hour)
		Expect(err).NotTo(HaveOccurred())
		Expect(reaped).To(BeEmpty())
	})
})

var _ = Describe("CurrentProcess", func() {
	It("records the start time in UTC so it survives a state-file round trip in any time zone", func() {
		self, err := CurrentProcess(os.Getpid())
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(self)
		Expect(err).NotTo(HaveOccurred())
		var decoded Process
		Expect(json.Unmarshal(data, &decoded)).To(Succeed())
		Expect(self.StartedAt.Location()).To(Equal(time.UTC))
		Expect(decoded).To(Equal(self))
	})
})

var _ = Describe("SurfaceFromEnvironment", func() {
	It("reads the cmux pane from the captured environment", func() {
		Expect(SurfaceFromEnvironment(map[string]string{
			"CMUX_SURFACE_ID":   "surface-a",
			"CMUX_WORKSPACE_ID": "workspace-a",
			"CMUX_PORT":         "9150",
			"CMUX_CLAUDE_PID":   "33088",
		})).To(Equal(&Surface{SurfaceID: "surface-a", WorkspaceID: "workspace-a", Port: 9150, ClaudePID: 33088}))
	})

	It("returns no surface when CMUX markers are absent", func() {
		Expect(SurfaceFromEnvironment(map[string]string{"PATH": "/usr/bin"})).To(BeNil())
	})
})

var _ = Describe("DefaultDir", func() {
	It("uses XDG_CACHE_HOME when it is set", func() {
		cache := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_CACHE_HOME", cache)
		dir, err := DefaultDir()
		Expect(err).NotTo(HaveOccurred())
		Expect(dir).To(Equal(filepath.Join(cache, "captain", "session")))
	})

	It("falls back to the user cache directory when XDG_CACHE_HOME is unset", func() {
		GinkgoT().Setenv("XDG_CACHE_HOME", "")
		userCache, err := os.UserCacheDir()
		Expect(err).NotTo(HaveOccurred())
		dir, err := DefaultDir()
		Expect(err).NotTo(HaveOccurred())
		Expect(dir).To(Equal(filepath.Join(userCache, "captain", "session")))
	})
})

var _ = Describe("Live", func() {
	It("accepts the current process with its recorded start time", func() {
		self, err := CurrentProcess(os.Getpid())
		Expect(err).NotTo(HaveOccurred())
		Expect(self.StartedAt.IsZero()).To(BeFalse())
		Expect(Live(self)).To(BeTrue())
	})

	It("refuses a live PID whose start time differs, as after PID reuse", func() {
		self, err := CurrentProcess(os.Getpid())
		Expect(err).NotTo(HaveOccurred())
		self.StartedAt = self.StartedAt.Add(-time.Hour)
		Expect(Live(self)).To(BeFalse())
	})

	It("refuses a process that has exited", func() {
		cmd := exec.Command("true")
		Expect(cmd.Run()).To(Succeed())
		Expect(Live(Process{PID: cmd.Process.Pid, StartedAt: time.Now()})).To(BeFalse())
	})

	It("refuses a record with no PID", func() {
		Expect(Live(Process{})).To(BeFalse())
	})
})
