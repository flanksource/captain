package cli

import (
	"context"
	"fmt"
	"slices"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/captain/pkg/session/load"
	sessionquery "github.com/flanksource/captain/pkg/session/query"
	sessioncache "github.com/flanksource/captain/pkg/session/query/cache"
	"github.com/flanksource/commons/logger"
)

func fillSessionReadPage(ctx context.Context, db sessionGetStore, folded sessionquery.FoldedOverview, view sessioncache.View, opts SessionGetOptions) error {
	captainDB, ok := db.(*database.DB)
	if !ok {
		return fmt.Errorf("captain session %s requires a database transcript reader", folded.Session.ID)
	}
	detail := view.Detail
	var provider *session.Session
	var err error
	if !sessionquery.UsesConfiguredTranscript(ctx) {
		provider, err = parsedTranscript(ctx, db, folded.Session, folded.Transcript)
		if err != nil {
			return err
		}
	}
	hasTranscript := provider != nil || folded.Session.MessageCount > 0 || folded.Transcript != nil && folded.Transcript.MessageCount > 0 || sessionquery.UsesConfiguredTranscript(ctx)
	if provider != nil {
		detail.Events, detail.Turns = provider.Events, provider.Turns
	}
	var supplement *session.Session
	if facetSupplied(view.Facets, load.FacetPrompt) {
		supplement, err = sessionquery.ReadPromptTranscript(ctx, db, folded.Session.ID, hasTranscript)
		if err != nil {
			return err
		}
	}
	if !hasTranscript {
		if supplement != nil {
			detail.Messages, detail.Events = supplement.Messages, supplement.Events
		}
		derivePagedAwaiting(detail)
		return pageSessionTranscript(detail, opts)
	}
	if err := fillTranscriptPage(ctx, captainDB, folded, detail, provider, supplement, opts); err != nil {
		return err
	}
	load.Reconcile(detail, detail.Requests)
	full := opts.Offset == 0 && opts.Before == "" && opts.Limit == 0 && opts.Tail == 0
	if full || opts.Tail > 0 && opts.Tail >= min(sessionquery.DefaultTranscriptPageSize, transcriptMessageCount(detail)) {
		derivePagedAwaiting(detail)
		return nil
	}
	latest, _, err := sessionquery.ReadTranscriptWindow(ctx, captainDB, folded, provider, sessionquery.TranscriptWindowOptions{Tail: sessionquery.DefaultTranscriptPageSize})
	if err != nil {
		return err
	}
	meta := *detail
	meta.Messages = latest
	derivePagedAwaiting(&meta)
	detail.AwaitingInput = meta.AwaitingInput
	return nil
}

func transcriptMessageCount(detail *session.Session) int {
	if detail.Window != nil {
		return detail.Window.Messages
	}
	return len(detail.Messages)
}

func derivePagedAwaiting(detail *session.Session) {
	if err := load.DeriveAwaitingInput(detail); err != nil {
		logger.Warnf("captain session %s: awaiting input: %v", detail.ID, err)
	}
}

func fillTranscriptPage(ctx context.Context, db *database.DB, folded sessionquery.FoldedOverview, detail, provider, supplement *session.Session, opts SessionGetOptions) error {
	messages, total, err := sessionquery.ReadTranscriptWindow(ctx, db, folded, provider, sessionquery.TranscriptWindowOptions{
		Before: opts.Before, Tail: opts.Tail, Offset: opts.Offset, Limit: opts.Limit,
	})
	if err != nil {
		return err
	}
	if supplement != nil && opts.Before == "" && opts.Offset == 0 {
		detail.Events = append(detail.Events, supplement.Events...)
		for _, notice := range supplement.Messages {
			if !slices.ContainsFunc(messages, func(message session.Message) bool { return message.ID == notice.ID }) {
				messages = append(messages, notice)
				total++
			}
		}
		if opts.Tail > 0 && len(messages) > opts.Tail {
			messages = messages[len(messages)-opts.Tail:]
		} else if opts.Tail == 0 && opts.Limit > 0 && len(messages) > opts.Limit {
			messages = messages[:opts.Limit]
		}
	}
	totalEvents := len(detail.Events)
	if opts.Before != "" {
		detail.Events = nil
	} else {
		detail.Events = pageTranscriptRows(detail.Events, opts)
	}
	summarizePagedTurns(detail, opts)
	detail.Messages = messages
	if sessionquery.UsesConfiguredTranscript(ctx) && total > 0 {
		detail.Window = nil
	}
	if len(messages) != total || len(detail.Events) != totalEvents {
		toolCalls := max(folded.Session.ToolCallCount, int64(session.CountToolParts(messages)))
		if provider != nil {
			toolCalls = int64(session.CountToolParts(provider.Messages))
		}
		detail.Window = &session.TranscriptWindow{Messages: total, Events: totalEvents, ToolCalls: int(toolCalls)}
	}
	return nil
}
