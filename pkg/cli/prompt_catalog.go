package cli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/flanksource/captain/internal/snapshots"
	"github.com/flanksource/clicky/cache/swr"
)

// CatalogPrompt contains the immutable fields used by prompt browsers.
type CatalogPrompt struct {
	ID, SourceKind, SourceID, Source string
	Path, RelPath, Content           string
	Name, Description, ParseError    string
}

// PromptCatalog freezes source precedence and content for one discovery pass.
type PromptCatalog struct {
	Sources []PromptSourceInfo
	Prompts []CatalogPrompt
	byName  map[string][]promptRecord
	byID    map[string]CatalogPrompt
}

type promptDocument struct {
	Summary PromptSummary
	Content string
}

func loadPromptDocument(ctx context.Context, record promptRecord) (promptDocument, error) {
	content, err := readPromptContent(record)
	if err != nil {
		if record.LinkError == nil && record.ReadPath == "" {
			return promptDocument{}, err
		}
		return promptDocument{Summary: promptLinkWarning(record, err)}, nil
	}
	key := fmt.Sprintf("%#v/%x", basePromptSummary(record), sha256.Sum256([]byte(content)))
	return swr.LoadLocal(ctx, snapshots.Pool, snapshots.Prompts, key, func(context.Context) (promptDocument, error) {
		return promptDocument{Summary: promptSummaryOrRepair(record, content), Content: content}, nil
	})
}

func catalogDocument(summary PromptSummary, content string) CatalogPrompt {
	return CatalogPrompt{ID: summary.ID, SourceKind: summary.SourceKind, SourceID: summary.SourceID, Source: summary.Source,
		Path: summary.Path, RelPath: summary.RelPath, Content: content, Name: summary.Name, Description: summary.Description, ParseError: summary.ParseError}
}

func LoadPromptCatalog(ctx context.Context, directory string) (PromptCatalog, error) {
	ctx, err := PromptContext(ctx, directory)
	if err != nil {
		return PromptCatalog{}, err
	}
	sources, err := buildPromptSources(ctx, promptSourceOptions{})
	if err != nil {
		return PromptCatalog{}, err
	}
	catalog := PromptCatalog{Sources: describePromptSources(sources), byName: map[string][]promptRecord{}, byID: map[string]CatalogPrompt{}}
	for _, source := range promptLookupSources(sources) {
		records, err := listPromptRecordsFromSource(source)
		if err != nil {
			return PromptCatalog{}, err
		}
		for _, record := range records {
			if err := ctx.Err(); err != nil {
				return PromptCatalog{}, err
			}
			doc, err := loadPromptDocument(ctx, record)
			if err != nil {
				return PromptCatalog{}, err
			}
			item := catalogDocument(doc.Summary, doc.Content)
			catalog.Prompts = append(catalog.Prompts, item)
			catalog.byID[item.ID] = item
			name := strings.TrimSuffix(filepath.Base(record.Rel), ".prompt")
			if matches := catalog.byName[name]; len(matches) == 0 || matches[0].Source.ID == source.ID {
				catalog.byName[name] = append(matches, record)
			}
		}
	}
	sort.SliceStable(catalog.Prompts, func(i, j int) bool {
		a, b := catalog.Prompts[i], catalog.Prompts[j]
		if a.SourceKind != b.SourceKind {
			return a.SourceKind < b.SourceKind
		}
		return a.RelPath < b.RelPath
	})
	return catalog, nil
}

func (c PromptCatalog) Lookup(reference string) (CatalogPrompt, error) {
	reference = strings.TrimSpace(reference)
	if item, ok := c.byID[reference]; ok {
		return item, nil
	}
	record, err := selectPromptRecord(reference, c.byName[strings.TrimSuffix(reference, ".prompt")])
	if err != nil {
		return CatalogPrompt{}, err
	}
	item, ok := c.byID[record.ID]
	if !ok {
		return CatalogPrompt{}, fmt.Errorf("missing catalog record %q", record.ID)
	}
	return item, nil
}
