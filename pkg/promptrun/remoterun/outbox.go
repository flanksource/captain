// The run's messages as files: the environment writes them to numbered segments in an outbox
// directory and notes each on its stdout, and the caller reads the segments the notices name.
package remoterun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// KindSegment is a notice, on the run's stdout, that segment Seq of its outbox is sealed.
const KindSegment = "segment"

// segmentDelay is the longest a message that doesn't seal its segment at once waits there for
// more.
var segmentDelay = time.Second

// segmentSize is the size at which a segment is sealed without waiting. A message that would take
// a segment past it starts the next one.
var segmentSize = 1 << 20

// segmentName is the name of segment seq in its outbox.
func segmentName(seq int) string {
	return strconv.Itoa(seq) + ".jsonl"
}

// Outbox is the environment's side of the channel with the run's messages kept in dir: each is
// appended to the current segment, which is sealed under its number and noted on out, the
// process's stdout. A call, the run's start and its result seal it at once, as the run waits on
// them or ends with them; other messages wait segmentDelay for more, or until the segment reaches
// segmentSize. Replies to calls come from in, its stdin.
func Outbox(dir string, out io.Writer, in io.Reader) (Serve, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Serve{}, fmt.Errorf("make the run's outbox %s: %w", dir, err)
	}
	o := &outbox{dir: dir, notices: json.NewEncoder(out)}
	return serveWith(o.append, in), nil
}

type outbox struct {
	dir     string
	notices *json.Encoder

	mu      sync.Mutex
	seq     int
	pending bytes.Buffer
	waiting *time.Timer
}

// append adds message to the current segment, and seals it when message, or its size, says to. A
// message whose seal fails is taken back out, as its sender is told it wasn't sent.
func (o *outbox) append(message Message) error {
	data, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("encode the run's %s message: %w", message.Kind, err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.pending.Len() > 0 && o.pending.Len()+len(data)+1 > segmentSize {
		if err := o.seal(); err != nil {
			return err
		}
	}
	before := o.pending.Len()
	o.pending.Write(data)
	o.pending.WriteByte('\n')
	if sealsAtOnce(message.Kind) || o.pending.Len() >= segmentSize {
		err := o.seal()
		// A segment written but not noted is read all the same, once the run's output ends.
		if err != nil && o.pending.Len() > before {
			o.pending.Truncate(before)
		}
		return err
	}
	if o.waiting == nil {
		o.waiting = time.AfterFunc(segmentDelay, o.sealWaiting)
	}
	return nil
}

// sealsAtOnce is whether a message of kind seals its segment at once: the run waits on a call's
// reply, and its start and result are what the caller acts on.
func sealsAtOnce(kind string) bool {
	switch kind {
	case KindStarted, KindResult, KindTool, KindApproval, KindHost:
		return true
	}
	return false
}

// sealWaiting seals what waited segmentDelay. A seal that fails is tried again, and reported, with
// the next message.
func (o *outbox) sealWaiting() {
	o.mu.Lock()
	defer o.mu.Unlock()
	_ = o.seal()
}

// seal writes the current segment beside its final name and renames it there, so the caller never
// reads half a segment, then notes it on the run's stdout. A segment that can't be written stays
// current, to be sealed with the next message: what waited there isn't lost, and the order holds.
func (o *outbox) seal() error {
	if o.waiting != nil {
		o.waiting.Stop()
		o.waiting = nil
	}
	if o.pending.Len() == 0 {
		return nil
	}
	seq := o.seq + 1
	part := filepath.Join(o.dir, strconv.Itoa(seq)+".part")
	err := os.WriteFile(part, o.pending.Bytes(), 0o600)
	if err == nil {
		err = os.Rename(part, filepath.Join(o.dir, segmentName(seq)))
	}
	if err != nil {
		return fmt.Errorf("seal segment %d of the run's outbox: %w", seq, err)
	}
	o.seq = seq
	o.pending.Reset()
	// A segment the run couldn't note is still read: the caller reads on once the run's output ends.
	if err := o.notices.Encode(Message{Kind: KindSegment, Seq: seq}); err != nil {
		return fmt.Errorf("note segment %d of the run's outbox: %w", seq, err)
	}
	return nil
}

// Messages is the caller's side of the outbox at dir: the run's messages, as Relay reads them. It
// passes on what the run sends on out, its process's stdout, and in place of each segment notice
// reads every segment up to the one noted, in order, with read, which reports a missing segment as
// fs.ErrNotExist. A notice the run didn't get to send is covered by the next; once out ends, it
// reads on through the segments that follow until one is missing, so a run that ended before
// noting its last segment loses nothing. A segment that is noted but missing, is more than limit
// bytes, or can't be read ends the messages with why. Close stops it reading segments; reading out
// stops when out ends, as it does with ctx.
func Messages(ctx context.Context, out io.Reader, dir string, read func(context.Context, string) (io.ReadCloser, error), limit int64) io.ReadCloser {
	reader, writer := io.Pipe()
	m := &messages{dir: dir, read: read, limit: limit, to: writer}
	go func() { _ = writer.CloseWithError(m.relay(ctx, out)) }()
	return reader
}

type messages struct {
	dir   string
	read  func(context.Context, string) (io.ReadCloser, error)
	limit int64
	to    io.Writer
}

// relay passes on out's messages and the segments its notices name, then the segments after them.
func (m *messages) relay(ctx context.Context, out io.Reader) error {
	notices := json.NewDecoder(out)
	read := 0
	for {
		var raw json.RawMessage
		if err := notices.Decode(&raw); err != nil {
			if !errors.Is(err, io.EOF) {
				return err
			}
			return m.readOn(ctx, read)
		}
		var notice struct {
			Kind string `json:"kind"`
			Seq  int    `json:"seq"`
		}
		if json.Unmarshal(raw, &notice) != nil || notice.Kind != KindSegment {
			if _, err := m.to.Write(append(raw, '\n')); err != nil {
				return err
			}
			continue
		}
		for ; read < notice.Seq; read++ {
			found, err := m.segment(ctx, read+1)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("segment %d of the run's outbox is missing, though the run noted segment %d", read+1, notice.Seq)
			}
		}
	}
}

// readOn passes on the segments after segment read, until one is missing.
func (m *messages) readOn(ctx context.Context, read int) error {
	for seq := read + 1; ; seq++ {
		found, err := m.segment(ctx, seq)
		if err != nil || !found {
			return err
		}
	}
}

// segment passes on segment seq, and reports whether it is there.
func (m *messages) segment(ctx context.Context, seq int) (bool, error) {
	file, err := m.read(ctx, path.Join(m.dir, segmentName(seq)))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read segment %d of the run's outbox: %w", seq, err)
	}
	defer func() { _ = file.Close() }()
	copied, err := io.Copy(m.to, io.LimitReader(file, m.limit+1))
	if copied == 0 && errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read segment %d of the run's outbox: %w", seq, err)
	}
	if copied > m.limit {
		return false, fmt.Errorf("segment %d of the run's outbox is more than the %d bytes a segment may be", seq, m.limit)
	}
	return true, nil
}
