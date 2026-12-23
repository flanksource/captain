// A whole run's transcripts: the environment lists the files its agent, and captain for the
// API-mode calls it makes, write as they change, and the caller reads them and keeps them where
// they would be kept on its machine.
package substraterun

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/captain/pkg/promptrun/remoterun"
	"github.com/flanksource/commons/logger"
)

// transcriptRoots are where each agent writes its transcripts, under the home directory, and
// where captain writes those of API-mode calls (history.APITranscriptRoot).
var transcriptRoots = map[string]string{
	"api":    filepath.Join(".captain", "transcripts", "api"),
	"claude": filepath.Join(".claude", "projects"),
	"codex":  filepath.Join(".codex", "sessions"),
}

// transcriptInterval is how often the environment lists the transcripts that changed.
const transcriptInterval = 10 * time.Second

// transcriptWatcher lists the transcripts under home that changed since it last looked, for the
// caller to read from the environment.
type transcriptWatcher struct {
	home string
	// codexBase, when set, is the directory Codex's transcripts live under instead of home.
	codexBase string
	send      func(remoterun.Message) error
	// seen is each transcript as last looked at, by path, starting with the session's seeds.
	seen map[string]remoterun.TranscriptFile
	// listed are the transcripts a sync listed, by path: a seed the run leaves as it is never is.
	listed map[string]bool
}

// sourceHome is the directory source's transcript root is under.
func sourceHome(home, codexBase, source string) string {
	if source == "codex" && codexBase != "" {
		return codexBase
	}
	return home
}

// sync lists every transcript that changed since the last sync, and sends nothing when none did.
func (w *transcriptWatcher) sync() error {
	if w.seen == nil {
		w.seen = map[string]remoterun.TranscriptFile{}
	}
	if w.listed == nil {
		w.listed = map[string]bool{}
	}
	var changed []remoterun.TranscriptFile
	for _, source := range slices.Sorted(maps.Keys(transcriptRoots)) {
		dir := filepath.Join(sourceHome(w.home, w.codexBase, source), transcriptRoots[source])
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return filepath.SkipDir
				}
				return err
			}
			if entry.IsDir() || filepath.Ext(path) != ".jsonl" {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			name, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			file := remoterun.TranscriptFile{Source: source, Name: filepath.ToSlash(name), Size: info.Size(), Modified: info.ModTime()}
			if seen, ok := w.seen[path]; ok && seen.Size == file.Size && seen.Modified.Equal(file.Modified) {
				return nil
			}
			w.seen[path] = file
			w.listed[path] = true
			changed = append(changed, file)
			return nil
		})
		if err != nil {
			return fmt.Errorf("list the %s transcripts: %w", source, err)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if err := w.send(remoterun.TranscriptsMessage(remoterun.TranscriptFiles{Home: w.home, Files: changed})); err != nil {
		return fmt.Errorf("send the transcripts that changed: %w", err)
	}
	return nil
}

// all is every transcript the syncs listed.
func (w *transcriptWatcher) all() remoterun.TranscriptFiles {
	files := remoterun.TranscriptFiles{Home: w.home}
	for _, path := range slices.Sorted(maps.Keys(w.listed)) {
		files.Files = append(files.Files, w.seen[path])
	}
	return files
}

// every syncs w each interval until ctx ends, writing what it couldn't list to log.
func (w *transcriptWatcher) every(ctx context.Context, interval time.Duration, log io.Writer) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := w.sync(); err != nil && ctx.Err() == nil {
				fmt.Fprintln(log, err)
			}
		}
	}
}

// transcriptPath is where a transcript the environment listed goes under home: name under
// source's transcript directory. A source captain doesn't know, or a name that isn't a relative
// .jsonl path inside that directory, is refused.
func transcriptPath(home, source, name string) (string, error) {
	relative, err := transcriptRelative(source, name)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, relative), nil
}

// transcriptRelative is the path of source's transcript name relative to the home directory, the
// same in the environment as here, when the source is api, claude or codex and the name a relative
// .jsonl path inside its transcript directory.
func transcriptRelative(source, name string) (string, error) {
	root, ok := transcriptRoots[source]
	if !ok {
		return "", fmt.Errorf("transcript source %q is not api, claude or codex", source)
	}
	// No ".." at all, even one that cleans away: the name is joined under the agent's directory.
	if name == "" || filepath.IsAbs(name) || strings.Contains(name, "..") || filepath.Ext(name) != ".jsonl" {
		return "", fmt.Errorf("transcript name %q must be a relative .jsonl path inside %s's transcripts", name, source)
	}
	return filepath.Join(root, filepath.Clean(name)), nil
}

// resumeSeeds are the transcripts in's environment needs to resume its session: the caller's
// SeedTranscripts, or, for a caller that keeps no transcripts of its own, the session's files under
// this machine's home. A caller that keeps its own may run for others, whose sessions this home
// may hold, so it is never read for one.
func resumeSeeds(in promptrun.Input) ([]remoterun.Transcript, error) {
	id := in.Resolved.Spec.SessionID
	if id == "" {
		return nil, nil
	}
	if err := checkSessionID(id); err != nil {
		return nil, err
	}
	seeds := in.SeedTranscripts
	if len(seeds) == 0 {
		if in.OnTranscript != nil {
			return nil, fmt.Errorf("sandbox substrate can't resume session %s: its caller keeps the run's transcripts, so it must pass the session's as Input.SeedTranscripts", id)
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("sandbox substrate can't resume session %s: %w", id, err)
		}
		if seeds, err = localSessionTranscripts(home, id); err != nil {
			return nil, fmt.Errorf("sandbox substrate can't resume session %s: %w", id, err)
		}
		if len(seeds) == 0 {
			return nil, fmt.Errorf("sandbox substrate can't resume session %s: no transcript of it is under %s or %s", id,
				filepath.Join(home, transcriptRoots["claude"]), filepath.Join(home, transcriptRoots["codex"]))
		}
	}
	for _, seed := range seeds {
		if _, err := transcriptPath("", seed.Source, seed.Name); err != nil {
			return nil, fmt.Errorf("sandbox substrate can't resume session %s from its transcripts: %w", id, err)
		}
	}
	return seeds, nil
}

// checkSessionID refuses a session ID that would reach outside the transcript folders it is
// looked up in.
func checkSessionID(id string) error {
	if strings.ContainsAny(id, `/\*?[`) || strings.Contains(id, "..") {
		return fmt.Errorf("session ID %q is not one an agent writes", id)
	}
	return nil
}

// localSessionTranscripts are session id's transcripts under home: Claude's newest copy of the
// session with its subagents beside it, and Codex's rollouts of it.
func localSessionTranscripts(home, id string) ([]remoterun.Transcript, error) {
	claudeRoot := filepath.Join(home, transcriptRoots["claude"])
	codexRoot := filepath.Join(home, transcriptRoots["codex"])
	var files []string
	if newest := newestFile(globSession(claudeRoot, id)); newest != "" {
		subagents, _ := filepath.Glob(filepath.Join(strings.TrimSuffix(newest, ".jsonl"), "subagents", "*.jsonl"))
		files = append(append(files, newest), subagents...)
	}
	rollouts, _ := filepath.Glob(filepath.Join(codexRoot, "*", "*", "*", "rollout-*-"+id+".jsonl"))
	files = append(files, rollouts...)

	var seeds []remoterun.Transcript
	for _, file := range files {
		source, root := "claude", claudeRoot
		if strings.HasPrefix(file, codexRoot+string(filepath.Separator)) {
			source, root = "codex", codexRoot
		}
		name, err := filepath.Rel(root, file)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		seeds = append(seeds, remoterun.Transcript{Source: source, Name: filepath.ToSlash(name), Data: data})
	}
	return seeds, nil
}

// globSession is every copy of Claude session id under root, one per project folder.
func globSession(root, id string) []string {
	files, _ := filepath.Glob(filepath.Join(root, "*", id+".jsonl"))
	return files
}

func newestFile(files []string) string {
	var newest string
	var at time.Time
	for _, file := range files {
		if info, err := os.Stat(file); err == nil && (newest == "" || info.ModTime().After(at)) {
			newest, at = file, info.ModTime()
		}
	}
	return newest
}

// seedTranscripts puts seeds where their agents keep them under home, for the run to resume
// session id from, and returns them as a transcriptWatcher has seen them: a seed the run leaves as
// it is is never listed, so it goes back to no one. What an environment kept from an earlier run of the session is
// removed first, so the agent finds only the seeds.
func seedTranscripts(home, codexBase, id string, seeds []remoterun.Transcript) (map[string]remoterun.TranscriptFile, error) {
	if len(seeds) == 0 {
		return nil, nil
	}
	if err := checkSessionID(id); err != nil {
		return nil, err
	}
	stale, _ := filepath.Glob(filepath.Join(sourceHome(home, codexBase, "codex"), transcriptRoots["codex"], "*", "*", "*", "rollout-*-"+id+".jsonl"))
	for _, file := range globSession(filepath.Join(home, transcriptRoots["claude"]), id) {
		stale = append(stale, file, strings.TrimSuffix(file, ".jsonl"))
	}
	for _, path := range stale {
		if err := os.RemoveAll(path); err != nil {
			return nil, fmt.Errorf("remove session %s's earlier transcript: %w", id, err)
		}
	}
	seen := map[string]remoterun.TranscriptFile{}
	for _, seed := range seeds {
		path, err := transcriptPath(sourceHome(home, codexBase, seed.Source), seed.Source, seed.Name)
		if err == nil {
			err = writeAtomically(path, seed.Data)
		}
		if err != nil {
			return nil, fmt.Errorf("seed session %s's transcript: %w", id, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		seen[path] = remoterun.TranscriptFile{Source: seed.Source, Name: seed.Name, Size: info.Size(), Modified: info.ModTime()}
	}
	return seen, nil
}

// keepTranscripts keeps a whole run's transcripts under home, where the agent would keep them
// had it run here, so captain's monitor finds them as it finds a local run's. One it can't keep
// is a warning: the run stands.
func keepTranscripts(home, run string) func(source, name string, data []byte) {
	return func(source, name string, data []byte) {
		path, err := transcriptPath(home, source, name)
		if err == nil {
			err = writeAtomically(path, data)
		}
		if err != nil {
			logger.Warnf("substrate run %s sent a transcript that couldn't be kept: %v", run, err)
		}
	}
}

// writeAtomically writes data to path through a temporary file beside it, so a reader never sees
// half a transcript.
func writeAtomically(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".transcript-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(data)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
