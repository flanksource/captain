package query

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/cache/memory"
	"github.com/flanksource/clicky/cache/ordered"
	"github.com/flanksource/commons/logger"
	"github.com/google/uuid"
)

const (
	followQueueDepth = 16
	retainedThreads  = 32
	retainedBytes    = 32 << 20
	threadCursorTTL  = 10 * time.Minute
)

type threadKey struct {
	id      string
	scope   string
	options *TranscriptOptions
}

type activeThread struct {
	follower *follower
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	retired  chan struct{}
	refs     int

	mu          sync.Mutex
	subscribers map[chan []FollowEvent]struct{}
	started     bool
	terminal    bool
	err         error
}

func (h *followHub) followThread(ctx context.Context, f *follower, thread followThread, opts FollowOptions, options *TranscriptOptions) (<-chan FollowEvent, error) {
	key := threadKey{id: thread.primary.Session.ID.String(), scope: transcriptNamespace(ctx), options: options}
	active, err := h.acquireThread(ctx, key, f)
	if err != nil {
		return nil, err
	}
	release := func() { h.releaseThread(key, active) }
	events, err := active.attach(ctx, h, thread, opts, release)
	if err != nil {
		release()
	}
	return events, err
}

func (h *followHub) acquireThread(ctx context.Context, key threadKey, candidate *follower) (*activeThread, error) {
	for {
		h.threadsMu.Lock()
		active := h.threads[key]
		if active == nil {
			if h.recent == nil {
				var err error
				h.recent, err = memory.NewCache[*follower](memory.Options{MaxEntries: retainedThreads, MaxBytes: retainedBytes})
				if err != nil {
					h.threadsMu.Unlock()
					return nil, err
				}
				h.threads = make(map[threadKey]*activeThread)
			}
			f, err := h.recent.Get(ctx, key.cacheKey())
			if errors.Is(err, cache.ErrKeyNotFound) {
				f = candidate
				f.identity, f.streamID = key.id, uuid.NewString()
				f.options = key.options
			} else if err != nil {
				h.threadsMu.Unlock()
				return nil, err
			}
			workerCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			active = &activeThread{follower: f, ctx: workerCtx, cancel: cancel, done: make(chan struct{}), retired: make(chan struct{}), subscribers: make(map[chan []FollowEvent]struct{})}
			h.threads[key] = active
		} else if active.refs == 0 {
			h.threadsMu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-active.retired:
				continue
			}
		}
		active.refs++
		h.threadsMu.Unlock()
		return active, nil
	}
}

func (k threadKey) cacheKey() string {
	return fmt.Sprintf("%s/%s/%p", k.scope, k.id, k.options)
}

func (h *followHub) releaseThread(key threadKey, active *activeThread) {
	h.threadsMu.Lock()
	active.refs--
	last := active.refs == 0
	if last {
		active.cancel()
	}
	h.threadsMu.Unlock()
	if last {
		<-active.done
		h.threadsMu.Lock()
		// A terminal transcript no longer changes, so its follower stays retained
		// like a live one: the cursor a read just issued from it must resume.
		if active.err != nil {
			if err := h.recent.Del(context.Background(), key.cacheKey()); err != nil {
				logger.Warnf("drop expired Captain session %s transcript cursor: %v", key.id, err)
			}
		} else if active.follower.state != nil {
			if err := h.recent.Set(context.Background(), key.cacheKey(), active.follower, threadCursorTTL); err != nil {
				logger.Warnf("retain Captain session %s transcript cursor: %v", key.id, err)
			}
		}
		delete(h.threads, key)
		close(active.retired)
		h.threadsMu.Unlock()
	}
}

func (t *activeThread) attach(ctx context.Context, h *followHub, thread followThread, opts FollowOptions, release func()) (<-chan FollowEvent, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started {
		t.started = true
		t.start(ctx, h, thread)
	}
	if t.err != nil {
		return nil, t.err
	}
	var replay *fullTranscriptReplay
	var first []FollowEvent
	var err error
	if opts.Replay && opts.Tail == 0 && opts.After == "" && opts.Cursor == "" && t.follower.source.external == nil {
		replay, err = t.follower.fullReplay(ctx)
	} else {
		first, err = t.follower.initialEvents(ctx, opts)
	}
	t.follower.source.file = nil
	if err != nil {
		return nil, err
	}
	mail := make(chan []FollowEvent, followQueueDepth)
	if t.terminal {
		close(mail)
	} else {
		t.subscribers[mail] = struct{}{}
	}
	events := make(chan FollowEvent)
	go t.deliver(ctx, events, mail, first, replay, release)
	return events, nil
}

func (t *activeThread) start(ctx context.Context, h *followHub, thread followThread) {
	f := t.follower
	if f.materializer == nil {
		f.source = &followSource{follower: f}
		materializerOptions := ordered.Options[session.Message]{MaxPartitions: 1}
		if f.options != nil {
			materializerOptions.Lookback = f.options.Lookback
			f.source.external = f.options.Source
		}
		var err error
		f.materializer, err = ordered.New(f.source, materializerOptions)
		if err != nil {
			t.err = err
			close(t.done)
			return
		}
	}
	sub, err := h.subscribe(ctx, thread.sessionIDs(nil))
	if err != nil {
		t.err = err
		close(t.done)
		return
	}
	_, t.terminal, t.err = f.cycle(ctx, sub)
	if t.err != nil || t.terminal {
		f.stopTail()
		sub.close()
		close(t.done)
		return
	}
	go t.watch(sub)
}

func (t *activeThread) watch(sub *sessionSubscription) {
	defer close(t.done)
	defer sub.close()
	defer t.follower.stopTail()
	var tick <-chan time.Time
	if t.follower.source.external != nil {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		tick = ticker.C
	}
	for {
		tailSignal, tailErrs := t.follower.tailChannels()
		var err error
		select {
		case <-t.ctx.Done():
			return
		case <-sub.signal:
		case <-tailSignal:
		case <-tick:
		case err = <-sub.failed:
		case err = <-tailErrs:
		}
		if t.refresh(sub, err) {
			return
		}
	}
}

func (t *activeThread) refresh(sub *sessionSubscription, err error) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	var pending []FollowEvent
	if err == nil {
		pending, t.terminal, err = t.follower.cycle(t.ctx, sub)
		t.follower.source.file = nil
	}
	if err != nil {
		t.err = fmt.Errorf("follow Captain session %s: %w", t.follower.identity, err)
		pending = append(pending, FollowEvent{Err: t.err})
	}
	for mail := range t.subscribers {
		if len(pending) > 0 {
			select {
			case mail <- pending:
			default:
				for len(mail) > 0 {
					select {
					case <-mail:
					default:
					}
				}
				mail <- []FollowEvent{{Err: fmt.Errorf("captain session %s changed faster than the stream could read: %w", t.follower.identity, ErrTranscriptCursorExpired)}}
				close(mail)
				delete(t.subscribers, mail)
				continue
			}
		}
		if t.terminal || t.err != nil {
			close(mail)
			delete(t.subscribers, mail)
		}
	}
	return t.terminal || t.err != nil
}

func (t *activeThread) deliver(ctx context.Context, events chan<- FollowEvent, mail chan []FollowEvent, pending []FollowEvent, replay *fullTranscriptReplay, release func()) {
	defer close(events)
	defer release()
	defer func() {
		t.mu.Lock()
		delete(t.subscribers, mail)
		t.mu.Unlock()
	}()
	if replay != nil && !replay.send(ctx, events) {
		return
	}
	for {
		for _, event := range pending {
			select {
			case events <- event:
			case <-ctx.Done():
				return
			}
		}
		var more bool
		select {
		case <-ctx.Done():
			return
		case pending, more = <-mail:
			if !more {
				return
			}
		}
	}
}
