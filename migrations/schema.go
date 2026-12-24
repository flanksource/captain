package migrations

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing/fstest"

	commonsmigrate "github.com/flanksource/commons-db/migrate"
)

// renderSchema moves a migration file from the default schema to schemaName. SQL
// inside HCL functions and views names its objects, which commons-db cannot
// remap, so the HCL must declare the selected schema itself.
func renderSchema(content, extension, schemaName string) string {
	if strings.EqualFold(extension, ".hcl") {
		content = strings.NewReplacer(
			fmt.Sprintf("schema %q", DefaultSchema), fmt.Sprintf("schema %q", schemaName),
			"schema."+DefaultSchema, "schema."+schemaName,
		).Replace(content)
	}
	return strings.ReplaceAll(content, DefaultSchema+".", schemaName+".")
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
		content = []byte(renderSchema(string(content), path.Ext(name), schemaName))
		files[name] = &fstest.MapFile{Data: content}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("render Captain migration schema: %w", err)
	}
	return files, nil
}
