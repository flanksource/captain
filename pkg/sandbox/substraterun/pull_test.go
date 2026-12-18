// Tests the caller reading a run's transcripts from its environment: once per change, as they are
// listed, waiting longer between reads of a big one, within the caps on what a run may keep.
package substraterun

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/promptrun/remoterun"
	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentHome is the environment's home directory in these tests.
const agentHome = "/home/agent"

type keptTranscript struct{ source, name, data string }

// pulling is a run's environment and the puller reading its transcripts.
type pulling struct {
	t      *testing.T
	env    *substrate.Env
	puller *transcriptPuller
	stamp  time.Time

	mu   sync.Mutex
	kept []keptTranscript
}

func newPulling(t *testing.T, limits transcriptLimits) *pulling {
	return newPullingCodexUnder(t, limits, "")
}

// newPullingCodexUnder is newPulling for a run whose caller put Codex's transcripts under
// codexBase.
func newPullingCodexUnder(t *testing.T, limits transcriptLimits, codexBase string) *pulling {
	server := substratetest.Start(t)
	client, err := substrate.Dial(server.Options())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	env, err := client.Create(t.Context(), substrate.Environment{ID: "run-1"})
	require.NoError(t, err)
	p := &pulling{t: t, env: env, stamp: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)}
	p.puller = newTranscriptPuller("run-1", env.ReadFile, func(source, name string, data []byte) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.kept = append(p.kept, keptTranscript{source, name, string(data)})
	}, codexBase, limits)
	return p
}

// write writes content as claude's transcript name in the environment, and returns its listing.
func (p *pulling) write(name, content string) remoterun.TranscriptFile {
	p.t.Helper()
	require.NoError(p.t, p.env.WriteFile(p.t.Context(), agentHome+"/.claude/projects/"+name, 0o644, strings.NewReader(content)))
	p.stamp = p.stamp.Add(time.Second)
	return remoterun.TranscriptFile{Source: "claude", Name: name, Size: int64(len(content)), Modified: p.stamp}
}

func (p *pulling) list(files ...remoterun.TranscriptFile) {
	p.puller.list(remoterun.TranscriptFiles{Home: agentHome, Files: files})
}

func (p *pulling) finish() {
	p.puller.finish(p.t.Context())
}

func (p *pulling) keptSoFar() []keptTranscript {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]keptTranscript(nil), p.kept...)
}

var roomy = transcriptLimits{file: 1 << 20, run: 1 << 20, files: 10, interval: time.Hour}

func TestAListedTranscriptIsReadFromTheEnvironmentOncePerChange(t *testing.T) {
	p := newPulling(t, roomy)
	first := p.write("p/session-1.jsonl", "one\n")
	p.list(first)
	p.finish()
	p.list(first)
	p.finish()
	assert.Equal(t, []keptTranscript{{"claude", "p/session-1.jsonl", "one\n"}}, p.keptSoFar(), "an unchanged listing isn't read again")

	p.list(p.write("p/session-1.jsonl", "one\ntwo\n"))
	p.finish()
	assert.Equal(t, []keptTranscript{{"claude", "p/session-1.jsonl", "one\n"}, {"claude", "p/session-1.jsonl", "one\ntwo\n"}}, p.keptSoFar())
}

func TestTranscriptsAreReadAsTheyAreListed(t *testing.T) {
	p := newPulling(t, roomy)
	p.puller.start(t.Context())
	t.Cleanup(p.finish)
	p.list(p.write("p/session-1.jsonl", "one\n"))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, []keptTranscript{{"claude", "p/session-1.jsonl", "one\n"}}, p.keptSoFar())
	}, 5*time.Second, 10*time.Millisecond, "read without waiting for the run to end")
}

func TestATranscriptIsReadAgainOnlyAfterItsWaitUntilTheRunEnds(t *testing.T) {
	p := newPulling(t, roomy)
	p.puller.start(t.Context())
	p.list(p.write("p/session-1.jsonl", "one\n"))
	require.EventuallyWithT(t, func(c *assert.CollectT) { assert.Len(c, p.keptSoFar(), 1) }, 5*time.Second, 10*time.Millisecond)

	p.list(p.write("p/session-1.jsonl", "one\ntwo\n"))
	time.Sleep(200 * time.Millisecond)
	assert.Len(t, p.keptSoFar(), 1, "a change within the transcript's wait waits")
	p.finish()
	assert.Equal(t, keptTranscript{"claude", "p/session-1.jsonl", "one\ntwo\n"}, p.keptSoFar()[1], "the run's end reads what changed, wait or not")
}

func TestABiggerTranscriptWaitsLongerBetweenReads(t *testing.T) {
	assert.Equal(t, 10*time.Second, transcriptWait(10*time.Second, 0))
	assert.Equal(t, 10*time.Second, transcriptWait(10*time.Second, 4<<20))
	assert.Equal(t, 20*time.Second, transcriptWait(10*time.Second, 4<<20+1))
	assert.Equal(t, 160*time.Second, transcriptWait(10*time.Second, 64<<20))
}

func TestATranscriptBiggerThanATranscriptMayBeIsNotKept(t *testing.T) {
	log := captureLog(t)
	p := newPulling(t, transcriptLimits{file: 16, run: 1 << 20, files: 10, interval: time.Hour})
	p.list(p.write("p/big.jsonl", strings.Repeat("x", 17)))
	small := p.write("p/grew.jsonl", strings.Repeat("y", 40))
	small.Size = 4
	p.list(small)
	p.finish()
	assert.Empty(t, p.keptSoFar())
	assert.Contains(t, log.String(), "transcript claude/p/big.jsonl of substrate run run-1 isn't kept: it is 17 bytes, more than the 16 a transcript may be")
	assert.Contains(t, log.String(), "transcript claude/p/grew.jsonl of substrate run run-1 isn't kept: it is more than the 16 bytes a transcript may be")
}

func TestARunKeepsNoMoreTranscriptBytesThanItMay(t *testing.T) {
	log := captureLog(t)
	p := newPulling(t, transcriptLimits{file: 1 << 20, run: 20, files: 10, interval: time.Hour})
	p.list(p.write("p/a.jsonl", strings.Repeat("a", 12)))
	p.finish()
	p.list(p.write("p/b.jsonl", strings.Repeat("b", 12)))
	p.finish()
	p.list(p.write("p/a.jsonl", strings.Repeat("a", 15)))
	p.finish()
	assert.Equal(t, []keptTranscript{{"claude", "p/a.jsonl", strings.Repeat("a", 12)}, {"claude", "p/a.jsonl", strings.Repeat("a", 15)}}, p.keptSoFar(),
		"a transcript's new version replaces its old one in what the run keeps")
	assert.Contains(t, log.String(), "transcript claude/p/b.jsonl of substrate run run-1 isn't kept: the run's transcripts would be 24 bytes, more than the 20 a run may keep")
}

func TestARunListsNoMoreTranscriptsThanItMay(t *testing.T) {
	log := captureLog(t)
	p := newPulling(t, transcriptLimits{file: 1 << 20, run: 1 << 20, files: 1, interval: time.Hour})
	p.list(p.write("p/a.jsonl", "a\n"), p.write("p/b.jsonl", "b\n"), p.write("p/c.jsonl", "c\n"))
	p.finish()
	p.list(p.write("p/a.jsonl", "a\na\n"))
	p.finish()
	assert.Equal(t, []keptTranscript{{"claude", "p/a.jsonl", "a\n"}, {"claude", "p/a.jsonl", "a\na\n"}}, p.keptSoFar())
	assert.Contains(t, log.String(), "transcript claude/p/b.jsonl of substrate run run-1 isn't kept: the run already lists 1 transcripts, the most it may")
	assert.NotContains(t, log.String(), "p/c.jsonl", "only the first transcript over the cap is reported, however many a run lists")
}

func TestATranscriptNamedOutsideItsAgentsDirectoryIsNotRead(t *testing.T) {
	log := captureLog(t)
	p := newPulling(t, roomy)
	require.NoError(t, p.env.WriteFile(t.Context(), agentHome+"/.ssh/id.jsonl", 0o600, strings.NewReader("secret\n")))
	p.list(
		remoterun.TranscriptFile{Source: "claude", Name: "../../.ssh/id.jsonl", Size: 7, Modified: p.stamp},
		remoterun.TranscriptFile{Source: "claude", Name: agentHome + "/.ssh/id.jsonl", Size: 7, Modified: p.stamp},
		remoterun.TranscriptFile{Source: "gemini", Name: "a.jsonl", Size: 7, Modified: p.stamp},
	)
	p.puller.list(remoterun.TranscriptFiles{Home: "home/agent", Files: []remoterun.TranscriptFile{p.write("p/a.jsonl", "a\n")}})
	p.finish()
	assert.Empty(t, p.keptSoFar())
	assert.Contains(t, log.String(), `transcript claude/../../.ssh/id.jsonl of substrate run run-1 isn't kept: transcript name "../../.ssh/id.jsonl" must be a relative .jsonl path inside claude's transcripts`)
	assert.Contains(t, log.String(), `transcript claude//home/agent/.ssh/id.jsonl of substrate run run-1 isn't kept: transcript name "/home/agent/.ssh/id.jsonl" must be a relative .jsonl path inside claude's transcripts`)
	assert.Contains(t, log.String(), `transcript gemini/a.jsonl of substrate run run-1 isn't kept: transcript source "gemini" is not api, claude or codex`)
	assert.Contains(t, log.String(), `transcript claude/p/a.jsonl of substrate run run-1 isn't kept: the environment's home "home/agent" is not an absolute path`)
}

func TestARefusedTranscriptIsReportedOnce(t *testing.T) {
	log := captureLog(t)
	p := newPulling(t, transcriptLimits{file: 4, run: 1 << 20, files: 10, interval: time.Hour})
	p.list(p.write("p/big.jsonl", "12345"))
	p.finish()
	p.list(p.write("p/big.jsonl", "123456"))
	p.finish()
	assert.Equal(t, 1, strings.Count(log.String(), "transcript claude/p/big.jsonl of substrate run run-1 isn't kept"), log.String())
}

func TestATranscriptGoneFromTheEnvironmentIsAWarning(t *testing.T) {
	log := captureLog(t)
	p := newPulling(t, roomy)
	p.list(remoterun.TranscriptFile{Source: "claude", Name: "p/gone.jsonl", Size: 3, Modified: p.stamp})
	p.finish()
	assert.Empty(t, p.keptSoFar())
	assert.Contains(t, log.String(), "read transcript claude/p/gone.jsonl of substrate run run-1 from its environment: ")
}

func TestACodexTranscriptIsReadUnderTheBaseItsCallerSet(t *testing.T) {
	p := newPullingCodexUnder(t, roomy, codexRoot)
	require.NoError(t, p.env.WriteFile(t.Context(), agentHome+"/.codex/sessions/2026/12/21/rollout-a.jsonl", 0o644, strings.NewReader("in the home")))
	require.NoError(t, p.env.WriteFile(t.Context(), codexRoot+"/.codex/sessions/2026/12/21/rollout-a.jsonl", 0o644, strings.NewReader("under the base")))
	p.list(remoterun.TranscriptFile{Source: "codex", Name: "2026/12/21/rollout-a.jsonl", Size: 14, Modified: p.stamp})
	p.list(p.write("a.jsonl", "claude's"))
	p.finish()

	assert.Equal(t, []keptTranscript{
		{"claude", "a.jsonl", "claude's"},
		{"codex", "2026/12/21/rollout-a.jsonl", "under the base"},
	}, p.keptSoFar(), "Codex's is read under the base, and Claude's under the home the run listed")
}

func TestAReadTheRunsEndCutShortIsReadAgainWithoutAWarning(t *testing.T) {
	log := captureLog(t)
	p := newPulling(t, roomy)
	read := p.puller.read
	reading := make(chan struct{})
	var first sync.Once
	p.puller.read = func(ctx context.Context, path string) (io.ReadCloser, error) {
		cut := false
		first.Do(func() { cut = true })
		if cut {
			close(reading)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return read(ctx, path)
	}
	p.puller.start(t.Context())
	p.list(p.write("p/session-1.jsonl", "one\n"))
	<-reading
	p.finish()
	assert.Equal(t, []keptTranscript{{"claude", "p/session-1.jsonl", "one\n"}}, p.keptSoFar(), "the run's end reads what its stopping cut short")
	assert.NotContains(t, log.String(), "read transcript", "a read the run's end cut short didn't fail")
}

func TestATranscriptWhoseReadFailedIsReadAgain(t *testing.T) {
	log := captureLog(t)
	p := newPulling(t, roomy)
	read := p.puller.read
	failures := 2
	p.puller.read = func(ctx context.Context, path string) (io.ReadCloser, error) {
		if failures > 0 {
			failures--
			return nil, errors.New("the environment is busy")
		}
		return read(ctx, path)
	}
	busy := "read transcript claude/p/session-1.jsonl of substrate run run-1 from its environment: the environment is busy"
	p.list(p.write("p/session-1.jsonl", "one\n"))
	p.finish()
	p.finish()
	assert.Empty(t, p.keptSoFar())
	p.finish()
	assert.Equal(t, []keptTranscript{{"claude", "p/session-1.jsonl", "one\n"}}, p.keptSoFar(), "an unchanged listing whose read failed is read again")
	assert.Equal(t, 1, strings.Count(log.String(), busy), "a read failing again isn't reported again")

	failures = 1
	p.list(p.write("p/session-1.jsonl", "one\ntwo\n"))
	p.finish()
	assert.Equal(t, 2, strings.Count(log.String(), busy), "a read failing after one that didn't is reported")
}
