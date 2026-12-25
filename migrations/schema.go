package migrations

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing/fstest"

	commonsmigrate "github.com/flanksource/commons-db/migrate"
	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
)

const scriptsDir = "scripts"

// SchemaBundle contains HCL under tables/, SQL under definitions/ and run-once
// scripts under scripts/.
type SchemaBundle struct {
	fs.FS
	Exclude []string
	// ScriptSources maps each path under scripts/ to the ID recorded in
	// schema_migration_scripts, which is the file name without the folder.
	ScriptSources map[string]scripts.Source
}

// Bundle prepares Captain's files for a combined apply. A host copies them,
// with their paths unchanged, into the filesystem that holds its own files:
//
//	bundle, err := migrations.Bundle(schema)
//	// Copy bundle.FS and the host's files into files.
//	err = migrate.Apply(ctx, dsn, files,
//		migrate.WithName(migrations.Scope),
//		migrate.WithSchema(schema),
//		migrate.WithDefinitions("definitions"),
//		migrate.WithExclude(bundle.Exclude...),
//		migrate.WithScriptSources(bundle.ScriptSources),
//	)
//
// ScriptSources keeps Captain's scripts from running again on a database that
// already recorded them. The host's own scripts are not in it, so they keep
// their paths as IDs. WithScriptSources replaces any earlier mapping, so a host
// with its own mapping merges the two. Keep script file names and
// WithName(Scope) stable: changing either replays scripts.
func Bundle(schemaName string) (SchemaBundle, error) {
	files, err := schemaFilesystem(schemaName)
	if err != nil {
		return SchemaBundle{}, err
	}
	sources, err := scriptSources(files)
	if err != nil {
		return SchemaBundle{}, err
	}
	return SchemaBundle{FS: files, ScriptSources: sources, Exclude: []string{
		// 78 installs the check only after backfilling parent_relation.
		"captain_sessions.captain_sessions_parent_relation_valid",
		// 88 creates the search index only where pg_trgm is installed.
		"captain_session_overview_rows.captain_session_overview_rows_search_idx",
	}}, nil
}

// scriptSources keeps the IDs the scripts had before they moved into scripts/.
// A Source replaces the script's Path, ID and Name, and scripts run in Name order.
func scriptSources(files fs.FS) (map[string]scripts.Source, error) {
	names, err := fs.Glob(files, scriptsDir+"/*.sql")
	if err != nil {
		return nil, fmt.Errorf("list Captain migration scripts: %w", err)
	}
	sources := make(map[string]scripts.Source, len(names))
	for _, name := range names {
		id := path.Base(name)
		sources[name] = scripts.Source{ID: id, Name: id, Path: id}
	}
	return sources, nil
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
