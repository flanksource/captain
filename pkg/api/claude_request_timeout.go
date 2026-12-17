// Projects budget.requestTimeout onto Claude Code, whose per-request API timeout is the
// API_TIMEOUT_MS variable, for every Claude transport to set the same way.
package api

import "strconv"

// ClaudeRequestTimeoutEnv is budget.requestTimeout as Claude Code's
// API_TIMEOUT_MS: how long one request to the API may take before Claude Code
// gives it up and retries it. None declared is no variable, leaving Claude
// Code's own default.
func ClaudeRequestTimeoutEnv(budget Budget) (map[string]string, error) {
	timeout, err := budget.ParseRequestTimeout()
	if err != nil || timeout == 0 {
		return nil, err
	}
	return map[string]string{"API_TIMEOUT_MS": strconv.FormatInt(timeout.Milliseconds(), 10)}, nil
}
