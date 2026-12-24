// Reads the transcripts a run lists from its environment, for the caller to keep: as they change
// while the run lasts, and once more when it ends, within caps on what a run may bring back.
package substraterun

import (
	"context"
	"fmt"
	"io"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/promptrun/remoterun"
	"github.com/flanksource/commons/logger"
)

// transcriptLimits bound what a run's transcripts bring to the caller. The environment is the
// agent's, so what it lists, and what its files hold, is untrusted.
type transcriptLimits struct {
	// file is the most bytes one transcript may be.
	file int64
	// run is the most bytes a run's transcripts may be together.
	run int64
	// files is the most transcripts a run may list.
	files int
	// interval is the shortest wait between reads of one transcript.
	interval time.Duration
}

var defaultTranscriptLimits = transcriptLimits{file: 64 << 20, run: 256 << 20, files: 500, interval: transcriptInterval}

// transcriptWaitStep is how many bytes of a transcript add an interval to the wait between its
// reads: a transcript is read whole each time, so a big one is read less often.
const transcriptWaitStep = 4 << 20

// finalReadTimeout is the longest reading what changed at the end of a run may take.
const finalReadTimeout = time.Minute

// transcriptWait is the wait between reads of a transcript of size bytes: interval for each
// transcriptWaitStep bytes or part of them, and at least one.
func transcriptWait(interval time.Duration, size int64) time.Duration {
	steps := (size + transcriptWaitStep - 1) / transcriptWaitStep
	return interval * time.Duration(max(steps, 1))
}

// transcriptPuller reads the transcripts a run lists from its environment with read, and hands
// each to keep, the caller's. Reads happen one at a time, so keep is never called concurrently.
type transcriptPuller struct {
	run  string
	read func(ctx context.Context, path string) (io.ReadCloser, error)
	keep func(source, name string, data []byte)
	// codexBase, when set, is the directory Codex's transcripts live under in the environment,
	// instead of the home the run lists: the caller set it, so it never comes from the run.
	codexBase string
	limits    transcriptLimits

	mu      sync.Mutex
	listed  map[string]listedTranscript
	reads   map[string]transcriptRead
	refused map[string]bool
	// overListed is whether a transcript past the run's count was reported.
	overListed bool
	wake       chan struct{}
	stop       context.CancelFunc
	done       chan struct{}
}

// listedTranscript is a transcript as the environment last listed it, under its home.
type listedTranscript struct {
	home string
	file remoterun.TranscriptFile
}

// transcriptRead is what became of a transcript's last listing that was read or refused, and when
// it was last tried.
type transcriptRead struct {
	listed listedTranscript
	at     time.Time
	// kept is the size of the version the caller keeps, when it keeps one.
	kept  int64
	holds bool
	// failed is whether reading it failed when last tried.
	failed bool
}

func newTranscriptPuller(run string, read func(context.Context, string) (io.ReadCloser, error), keep func(source, name string, data []byte), codexBase string, limits transcriptLimits) *transcriptPuller {
	return &transcriptPuller{
		run: run, read: read, keep: keep, codexBase: codexBase, limits: limits,
		listed: map[string]listedTranscript{}, reads: map[string]transcriptRead{}, refused: map[string]bool{},
		wake: make(chan struct{}, 1),
	}
}

// list records the transcripts the environment listed, for the puller to read. A run lists at most
// limits.files transcripts: one past that isn't recorded, and only the first is reported.
func (p *transcriptPuller) list(files remoterun.TranscriptFiles) {
	p.mu.Lock()
	for _, file := range files.Files {
		key := file.Source + "/" + file.Name
		if _, ok := p.listed[key]; !ok && len(p.listed) >= p.limits.files {
			if !p.overListed {
				p.overListed = true
				logger.Warnf("transcript %s of substrate run %s isn't kept: the run already lists %d transcripts, the most it may", key, p.run, p.limits.files)
			}
			continue
		}
		p.listed[key] = listedTranscript{home: files.Home, file: file}
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// start reads the transcripts as they are listed, and those whose wait held them back once it
// ends, until finish.
func (p *transcriptPuller) start(ctx context.Context) {
	ctx, p.stop = context.WithCancel(ctx)
	p.done = make(chan struct{})
	go func() {
		defer close(p.done)
		ticker := time.NewTicker(p.limits.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			case <-ticker.C:
			}
			p.readChanged(ctx, false)
		}
	}()
}

// finish stops reading as transcripts are listed, then reads every listed transcript that changed
// since it was last read, wait or not: the run has ended, so this is the last read. It has
// finalReadTimeout to, whether or not ctx has ended.
func (p *transcriptPuller) finish(ctx context.Context) {
	if p.stop != nil {
		p.stop()
		<-p.done
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalReadTimeout)
	defer cancel()
	p.readChanged(ctx, true)
}

// readChanged reads each listed transcript that changed since it was last read, and whose wait
// since then is over unless last.
func (p *transcriptPuller) readChanged(ctx context.Context, last bool) {
	p.mu.Lock()
	var changed []string
	for _, key := range slices.Sorted(maps.Keys(p.listed)) {
		listed := p.listed[key]
		read, ok := p.reads[key]
		if ok && read.listed.home == listed.home && read.listed.file.Size == listed.file.Size && read.listed.file.Modified.Equal(listed.file.Modified) {
			continue
		}
		if ok && !last && time.Since(read.at) < transcriptWait(p.limits.interval, listed.file.Size) {
			continue
		}
		changed = append(changed, key)
	}
	p.mu.Unlock()
	for _, key := range changed {
		if ctx.Err() != nil {
			return
		}
		p.readOne(ctx, key, last)
	}
}

// readOne reads the transcript key as last listed and hands it to keep, unless it breaks one of
// the run's limits. A read that fails leaves the transcript changed, to be read again; one
// stopping the puller cut short, unless last, isn't a failure, as the run's end reads it again.
func (p *transcriptPuller) readOne(ctx context.Context, key string, last bool) {
	p.mu.Lock()
	listed := p.listed[key]
	previous := p.reads[key]
	var others int64
	for other, read := range p.reads {
		if other != key && read.holds {
			others += read.kept
		}
	}
	p.mu.Unlock()
	file := listed.file
	done := transcriptRead{listed: listed, at: time.Now(), kept: previous.kept, holds: previous.holds}
	refuse := func(reason string) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.reads[key] = done
		if !p.refused[key] {
			p.refused[key] = true
			logger.Warnf("transcript %s of substrate run %s isn't kept: %s", key, p.run, reason)
		}
	}

	relative, err := transcriptRelative(file.Source, file.Name)
	if err != nil {
		refuse(err.Error())
		return
	}
	if !path.IsAbs(listed.home) {
		refuse(fmt.Sprintf("the environment's home %q is not an absolute path", listed.home))
		return
	}
	if file.Size > p.limits.file {
		refuse(fmt.Sprintf("it is %d bytes, more than the %d a transcript may be", file.Size, p.limits.file))
		return
	}
	if total := others + file.Size; total > p.limits.run {
		refuse(fmt.Sprintf("the run's transcripts would be %d bytes, more than the %d a run may keep", total, p.limits.run))
		return
	}
	data, err := p.readFile(ctx, path.Join(sourceHome(listed.home, p.codexBase, file.Source), filepath.ToSlash(relative)))
	if err != nil {
		if ctx.Err() != nil && !last {
			return
		}
		// The listing it last read stays, so the transcript still counts as changed; a read that
		// fails again is reported once.
		p.mu.Lock()
		p.reads[key] = transcriptRead{listed: previous.listed, at: done.at, kept: previous.kept, holds: previous.holds, failed: true}
		p.mu.Unlock()
		if !previous.failed {
			logger.Warnf("read transcript %s of substrate run %s from its environment: %v", key, p.run, err)
		}
		return
	}
	// The file may have grown since it was listed.
	if int64(len(data)) > p.limits.file {
		refuse(fmt.Sprintf("it is more than the %d bytes a transcript may be", p.limits.file))
		return
	}
	if total := others + int64(len(data)); total > p.limits.run {
		refuse(fmt.Sprintf("the run's transcripts would be %d bytes, more than the %d a run may keep", total, p.limits.run))
		return
	}
	p.keep(file.Source, file.Name, data)
	done.kept, done.holds = int64(len(data)), true
	p.mu.Lock()
	p.reads[key] = done
	p.mu.Unlock()
}

// readFile reads at most one byte more than a transcript may be from the environment's file at
// guestPath, so a file past the limit shows without reading it all.
func (p *transcriptPuller) readFile(ctx context.Context, guestPath string) ([]byte, error) {
	reader, err := p.read(ctx, guestPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	return io.ReadAll(io.LimitReader(reader, p.limits.file+1))
}
