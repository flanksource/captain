package api

import (
	"maps"
	"regexp"
	"strings"
)

// Codex prefix rules match argv. Only translate literal words, never shell
// syntax, globs or exact matches that a prefix would broaden.
var bashDenyPrefix = regexp.MustCompile(`^Bash\(([a-zA-Z0-9_./+-]+(?: [a-zA-Z0-9_./+-]+)*):\*\)$`)

// SplitCommandDenies separates native command restrictions before foreign
// tool expansion would collapse them into a deny of every shell tool.
func (t Tools) SplitCommandDenies(runtime Runtime) (Tools, [][]string) {
	if runtime != RuntimeOf(OpenAI, ModeAgent) {
		return t, nil
	}
	remaining := t
	var prefixes [][]string
	for _, key := range sortedKeys(t) {
		if t[key] != ToolPolicyDeny {
			continue
		}
		rule, inScope := providerScopedRule(OpenAI, key)
		if !inScope {
			continue
		}
		if match := bashDenyPrefix.FindStringSubmatch(rule); match != nil {
			if len(prefixes) == 0 {
				remaining = maps.Clone(t)
			}
			delete(remaining, key)
			prefixes = append(prefixes, strings.Split(match[1], " "))
		}
	}
	return remaining, prefixes
}
