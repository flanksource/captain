package migrations

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing/fstest"

	commonsmigrate "github.com/flanksource/commons-db/migrate"
)

// SchemaBundle contains portable HCL, top-level scripts and SQL under definitions/.
type SchemaBundle struct {
	fs.FS
	Exclude []string
}

// Bundle prepares Captain's files and intrinsic exclusions for a combined apply.
// Keep script paths and WithName(Scope) stable: switching scope replays scripts.
func Bundle(schemaName string) (SchemaBundle, error) {
	files, err := schemaFilesystem(schemaName)
	if err != nil {
		return SchemaBundle{}, err
	}
	return SchemaBundle{FS: files, Exclude: []string{
		// 78 installs the check only after backfilling parent_relation.
		"captain_sessions.captain_sessions_parent_relation_valid",
		// 88 creates the search index only where pg_trgm is installed.
		"captain_session_overview_rows.captain_session_overview_rows_search_idx",
	}}, nil
}

// WithDefinitions prunes undeclared objects. Match every name that ends
// before captain_ or differs at any position in that prefix, including
// host triggers attached to Captain tables. Hosts supply their own boundary.
func standaloneExclusions() []string {
	const prefix = "captain_"
	var patterns []string
	for i, c := range prefix {
		if i > 0 {
			patterns = append(patterns, prefix[:i])
		}
		patterns = append(patterns, fmt.Sprintf("%s[^%c]*", prefix[:i], c))
	}
	// path.Match's * stops at a slash. Quoted PostgreSQL identifiers can
	// contain up to 63 bytes, and Captain never uses slashes in its names.
	for n := 1; n <= 63; n++ {
		patterns = append(patterns, strings.Repeat("*/", n)+"*")
	}
	return patterns
}

func schemaFilesystem(schemaName string) (fs.FS, error) {
	if err := commonsmigrate.ValidateSchemaName(schemaName); err != nil {
		return nil, fmt.Errorf("captain migration schema: %w", err)
	}
	if schemaName == DefaultSchema {
		return schemaFS, nil
	}
	files := fstest.MapFS{}
	err := fs.WalkDir(schemaFS, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		content, err := fs.ReadFile(schemaFS, name)
		if err != nil {
			return fmt.Errorf("read Captain migration %s: %w", name, err)
		}
		if strings.EqualFold(path.Ext(name), ".sql") {
			content = []byte(strings.ReplaceAll(string(content), DefaultSchema+".", schemaName+"."))
		}
		files[name] = &fstest.MapFile{Data: content}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("render Captain migration schema: %w", err)
	}
	return files, nil
}
