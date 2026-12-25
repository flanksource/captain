package migrations

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

var (
	sqlComment = regexp.MustCompile(`--[^\n]*`)
	// "public" the schema, not the role in FROM PUBLIC.
	publicRole = regexp.MustCompile(`(?i)\b(FROM|TO)\s+PUBLIC\s*;`)
	publicName = regexp.MustCompile(`(?i)\bpublic\b`)
	// A Captain relation or function that a Go string names without a schema.
	bareName = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|UPDATE|INTO|ONLY|TABLE|TRUNCATE|CONSTRAINTS|SELECT)\s+captain_\w+|'captain_\w+'::reg`)
	// Naming Captain's objects in public assumes it is installed there.
	publicCaptain = regexp.MustCompile(`(?i)\bpublic"?\.`)
)

// Captain can be installed in any schema, so its SQL must not name one.
func TestSQLNamesNoSchema(t *testing.T) {
	t.Parallel()
	err := fs.WalkDir(schemaFS, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(name) != ".sql" || slices.Contains(frozenScripts, name) {
			return err
		}
		data, err := fs.ReadFile(schemaFS, name)
		if err != nil {
			return err
		}
		content := publicRole.ReplaceAllString(sqlComment.ReplaceAllString(string(data), ""), "")
		if publicName.MatchString(content) {
			t.Errorf("%s names the public schema: name the object alone, or use current_schema()", name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A Go query must name Captain's schema: the connection can belong to a host
// whose search_path does not include it.
func TestGoQueriesNameCaptainsSchema(t *testing.T) {
	t.Parallel()
	files := 0
	for _, root := range []string{"../pkg", "../cmd"} {
		err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
				return err
			}
			files++
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, name, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(node ast.Node) bool {
				report := func(at token.Pos, found string) {
					t.Errorf("%s: %q: name it with DB.Relation or relation(tx, ...)", set.Position(at), found)
				}
				switch node := node.(type) {
				case *ast.CallExpr:
					call, ok := node.Fun.(*ast.SelectorExpr)
					if !ok || call.Sel.Name != "Table" || len(node.Args) == 0 {
						return true
					}
					if value, ok := stringValue(node.Args[0]); ok && strings.HasPrefix(value, "captain_") {
						report(node.Pos(), value)
					}
				case *ast.BasicLit:
					value, _ := stringValue(node)
					if found := bareName.FindString(value); found != "" {
						report(node.Pos(), found)
					}
					if publicCaptain.MatchString(value) {
						report(node.Pos(), "public.")
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files == 0 {
		t.Fatal("no Go files checked")
	}
}

func stringValue(node ast.Expr) (string, bool) {
	literal, ok := node.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return value, err == nil
}

// sqlglot reads the tables a LANGUAGE sql body uses to rebuild them before it
// validates a changed function. It finds none in a body it cannot parse, and
// the next change to that function then fails to apply.
func TestSQLFunctionBodiesParse(t *testing.T) {
	t.Parallel()
	names, err := fs.Glob(schemaFS, definitionsDir+"/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	body := regexp.MustCompile(`(?is)LANGUAGE\s+sql\b.*?\$(\w*)\$(.*?)\$\w*\$`)
	checked := 0
	for _, name := range names {
		data, err := fs.ReadFile(schemaFS, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range body.FindAllStringSubmatch(string(data), -1) {
			checked++
			if err := sqlBodyParses(match[2]); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no LANGUAGE sql bodies checked")
	}
}

func sqlBodyParses(body string) error {
	script, err := sqlglot.ParseMigrationScript(body, "postgres")
	if err != nil {
		return err
	}
	if !script.Complete || len(script.Diagnostics) > 0 {
		return fmt.Errorf("sqlglot cannot parse the body: %v", script.Diagnostics)
	}
	return nil
}
