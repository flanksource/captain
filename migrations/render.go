package migrations

import (
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/jackc/pgx/v5"
)

// frozenScripts change or reject rows by their current values, so running one
// again could affect data written since. sqlglot replays a script whose text
// changes, so their released text, which names public, stays as it is; another
// schema is substituted when the bundle is built. Do not add to this list: a new
// script names Captain's objects unqualified.
var frozenScripts = []string{
	"70_prompt_run_runtime.sql",
	"74_turn_request_approval_identity.sql",
	"76_model_call_cost_backfill.sql",
	"80_runtime_metadata_mode.sql",
	"82_gavel_transcript_parent_relation.sql",
	"84_prompt_run_session_lifecycle.sql",
}

// reservedWords cannot name a schema unquoted. They are PostgreSQL's
// pg_get_keywords() with catcode R or T.
var reservedWords = strings.Fields(`
all analyse analyze and any array as asc asymmetric authorization binary both
case cast check collate collation column concurrently constraint create cross
current_catalog current_date current_role current_schema current_time
current_timestamp current_user default deferrable desc distinct do else end
except false fetch for foreign freeze from full grant group having ilike in
initially inner intersect into is isnull join lateral leading left like limit
localtime localtimestamp natural not notnull null offset on only or order
outer overlaps placing primary references returning right select session_user
similar some symmetric system_user table tablesample then to trailing true
union unique user using variadic verbose when where window with`)

// renderFrozenScript quotes only a reserved word: quoting any other name would
// change the hash of the script in schemas that already ran it.
func renderFrozenScript(content, schemaName string) string {
	if slices.Contains(reservedWords, schemaName) {
		schemaName = pgx.Identifier{schemaName}.Sanitize()
	}
	return strings.ReplaceAll(content, DefaultSchema+".", schemaName+".")
}

// renderDefinitions supplies the two things a definition file cannot say
// without naming a schema:
//
//   - the schema of the object a statement creates, comments on, grants or
//     revokes, which sqlglot requires. Every other name resolves through the
//     search path.
//   - the path behind a function's SET search_path FROM CURRENT. pg_temp is
//     last because PostgreSQL otherwise searches it first, letting a caller's
//     temporary table stand in for Captain's inside a SECURITY DEFINER function.
//
// It works on tokens, so bodies, strings and comments are never changed.
func renderDefinitions(content, schemaName string) (string, error) {
	tokens, err := sqlglot.Tokenize(content, "postgres")
	if err != nil {
		return "", err
	}
	text := []rune(content)
	quoted := pgx.Identifier{schemaName}.Sanitize()

	var out strings.Builder
	copied := 0
	replace := func(from, to int, with string) {
		out.WriteString(string(text[copied:from]))
		out.WriteString(with)
		copied = to
	}
	for len(tokens) > 0 {
		end := slices.IndexFunc(tokens, func(t sqlglot.Token) bool { return t.Type == sqlglot.TokSEMICOLON })
		if end < 0 {
			end = len(tokens)
		}
		statement := tokens[:end]
		tokens = tokens[min(end+1, len(tokens)):]
		if len(statement) == 0 {
			continue
		}
		words := make([]string, len(statement))
		for i, token := range statement {
			words[i] = strings.ToLower(string(text[token.Start : token.End+1]))
		}
		target := definitionTarget(words)
		if target < 0 {
			return "", fmt.Errorf("unsupported definition: %.80s", string(text[statement[0].Start:]))
		}
		if target+1 < len(words) && words[target+1] == "." {
			return "", fmt.Errorf("%s names a schema; definitions must be unqualified", strings.Join(words[target:min(target+3, len(words))], ""))
		}
		replace(statement[target].Start, statement[target].Start, quoted+".")
		for i := target; i+3 < len(words); i++ {
			if slices.Equal(words[i:i+4], []string{"set", "search_path", "from", "current"}) {
				replace(statement[i].Start, statement[i+3].End+1, "SET search_path = pg_catalog, "+quoted+", pg_temp")
			}
		}
	}
	replace(len(text), len(text), "")
	return out.String(), nil
}

// definitionTarget is the index of the name a definition statement is about,
// or -1 for a statement sqlglot does not accept as a definition.
func definitionTarget(words []string) int {
	at := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	var kind int
	switch at(0) {
	case "create":
		kind = 1
		if at(1) == "or" && at(2) == "replace" {
			kind = 3
		} else if at(1) == "constraint" {
			kind = 2
		}
	case "comment":
		kind = 2
	case "grant", "revoke":
		kind = slices.Index(words, "on") + 1
	default:
		return -1
	}
	target := kind + 1
	switch at(kind) {
	case "function", "view":
	case "trigger":
		// A trigger is named without a schema; its table is the target.
		on := slices.Index(words[min(kind+2, len(words)):], "on")
		if on < 0 {
			return -1
		}
		target = kind + 2 + on + 1
	default:
		return -1
	}
	if target >= len(words) {
		return -1
	}
	return target
}
