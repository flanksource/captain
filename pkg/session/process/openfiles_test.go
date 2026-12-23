package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestClassifyOpenSessionFile(t *testing.T) {
	cases := []struct {
		name       string
		path       string
		wantSource string
		wantID     string
		wantKind   string
	}{
		{
			name:       "codex rollout",
			path:       "/Users/moshe/.codex/sessions/2026/07/09/rollout-2026-07-09T08-45-27-019f4568-d9a2-76c0-9ab1-2e465c2d5e35.jsonl",
			wantSource: "codex",
			wantID:     "019f4568-d9a2-76c0-9ab1-2e465c2d5e35",
			wantKind:   "codex",
		},
		{
			name:       "claude root",
			path:       "/Users/moshe/.claude/projects/-Users-moshe-work/b3c450b5-aab4-4834-9420-33a1839e15b8.jsonl",
			wantSource: "claude",
			wantID:     "b3c450b5-aab4-4834-9420-33a1839e15b8",
			wantKind:   "root",
		},
		{
			name:       "claude subagent",
			path:       "/Users/moshe/.claude/projects/-Users-moshe-work/b3c450b5/subagents/agent-ae31f6111faba5d7b.jsonl",
			wantSource: "claude",
			wantID:     "ae31f6111faba5d7b",
			wantKind:   "subagent",
		},
		{name: "non-jsonl", path: "/Users/moshe/.codex/logs_2.sqlite"},
		{name: "unrelated jsonl", path: "/Users/moshe/notes/todo.jsonl"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source, id, kind := classifyOpenSessionFile(tc.path)
			if source != tc.wantSource || id != tc.wantID || kind != tc.wantKind {
				t.Fatalf("classify(%q) = (%q,%q,%q), want (%q,%q,%q)",
					tc.path, source, id, kind, tc.wantSource, tc.wantID, tc.wantKind)
			}
		})
	}
}

func TestOpenSessionFiles(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("open files cannot be listed here")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(dir, "projects", "-work", "b3c450b5-aab4-4834-9420-33a1839e15b8.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{transcript, filepath.Join(dir, "todo.jsonl"), filepath.Join(dir, "logs.sqlite")} {
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
	}
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}

	got := OpenSessionFiles([]int{os.Getpid(), gone.Process.Pid})
	if want := map[int][]string{os.Getpid(): {transcript}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("OpenSessionFiles = %v, want %v", got, want)
	}
}
