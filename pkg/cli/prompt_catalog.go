package cli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/golang-lru/v2/expirable"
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

type promptCacheKey struct {
	ID, Path, Label string
	Digest          [sha256.Size]byte
}

// Revalidate mutable sources by content, including host filesystems whose
// timestamps are absent. Never retain contexts, file handles or run inputs.
var promptL0 = expirable.NewLRU[promptCacheKey, CatalogPrompt](512, nil, 0)

func catalogPrompt(record promptRecord) (CatalogPrompt, error) {
	content, err := readPromptContent(record)
	if err != nil {
		if record.LinkError == nil && record.ReadPath == "" {
			return CatalogPrompt{}, err
		}
		return catalogDocument(promptLinkWarning(record, err), ""), nil
	}
	key := promptCacheKey{ID: record.ID, Path: record.Path, Label: record.Source.Label, Digest: sha256.Sum256([]byte(content))}
	if item, ok := promptL0.Get(key); ok {
		return item, nil
	}
	item := catalogDocument(promptSummaryOrRepair(record, content), content)
	if item.ParseError == "" {
		promptL0.Add(key, item)
	}
	return item, nil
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
			item, err := catalogPrompt(record)
			if err != nil {
				return PromptCatalog{}, err
			}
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
