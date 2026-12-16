package database

import (
	"fmt"
	"strings"

	"github.com/flanksource/captain/pkg/session"
)

func (o SessionOverview) DisplayTitle() string {
	meta := session.DecodeMetadata(o.Metadata)
	if meta.TitleSource != string(SessionTitleUser) && strings.TrimSpace(meta.Name) != "" {
		return strings.Join(strings.Fields(meta.Name), " ")
	}
	if title := optionalString(o.Title); strings.TrimSpace(title) != "" {
		return strings.Join(strings.Fields(title), " ")
	}
	if title := session.DeriveTitle(optionalString(o.InitialPrompt)); title != "" {
		return title
	}
	if slug := optionalString(o.Slug); slug != "" {
		return slug
	}
	id := optionalString(o.ProviderSessionID)
	if id == "" {
		id = o.ID.String()
	}
	short := id[:min(12, len(id))]
	if model := optionalString(o.Model); model != "" {
		return model + " - " + short
	}
	if o.PID != nil {
		return fmt.Sprintf("%s process %d", o.Source, *o.PID)
	}
	return short
}

func (r *SessionListSummary) resolveTitle() {
	title := SessionOverview{
		ID: r.ID, ProviderSessionID: r.ProviderSessionID, Source: r.Source, Metadata: r.Metadata,
		Title: r.Title, InitialPrompt: r.InitialPrompt, Slug: r.Slug, Model: r.Model, PID: r.PID,
	}.DisplayTitle()
	r.Title = &title
}
