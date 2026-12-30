package agentcreds

import "strings"

const ClaudeSubscriptionPrefix = "sk-ant-oat"

func IsClaudeSubscriptionToken(value string) bool {
	return strings.HasPrefix(strings.TrimSpace(value), ClaudeSubscriptionPrefix)
}
