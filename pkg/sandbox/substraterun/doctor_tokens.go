package substraterun

import (
	"context"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/agentcreds"

	"github.com/flanksource/captain/pkg/substrate"
	"github.com/golang-jwt/jwt/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

func (opts DoctorOptions) modelChecks(ctx context.Context, o options) []Check {
	var rows []Check
	if ref := o.codex; ref != nil {
		rows = append(rows, opts.codexChecks(ctx, ref)...)
		if opts.KubeContext == "" {
			opts.KubeContext = ref.context
		}
	}
	for _, c := range o.egress.Credentials {
		if ValidateCredentialURI(c.URI) == nil {
			rows = append(rows, opts.gatewayChecks(ctx, c)...)
		}
	}
	return rows
}

func (opts DoctorOptions) codexChecks(ctx context.Context, ref *codexSecret) []Check {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	p := modelProbe{name: "Codex", defaults: opts.AI}
	auth, err := ref.auth()
	if err == nil {
		p.account, p.token, err = auth.Inspect(ctx)
	}
	if err != nil {
		return []Check{{Check: "Codex Secret", Status: "failed", Detail: err.Error()}}
	}
	rows := []Check{{Check: "Codex Secret", Status: "ok", Detail: ref.context + " · " + ref.namespace + "/" + ref.name + " · write-back enabled"}}
	row := Check{Check: "Codex token", Status: "ok", Detail: "ChatGPT OAuth · refresh token present"}
	var claims jwt.RegisteredClaims
	if _, _, err := jwt.NewParser().ParseUnverified(p.token, &claims); err != nil {
		row.Status, row.Detail = "unavailable", "ChatGPT OAuth · cannot inspect access token"
		return append(rows, row)
	}
	if claims.ExpiresAt != nil {
		row.Detail += " · expires " + claims.ExpiresAt.UTC().Format(time.RFC3339)
		if time.Now().After(claims.ExpiresAt.Time) {
			row.Status = "warning"
			row.Detail += " · expired, doctor does not refresh"
			return append(rows, row)
		}
	}
	return append(append(rows, row), p.inspect(ctx)...)
}

func (opts DoctorOptions) gatewayChecks(ctx context.Context, c substrate.Credential) []Check {
	p := modelProbe{defaults: opts.AI}
	kind, prefix := "API key", "sk-"
	switch {
	case c.Host == "api.anthropic.com" && c.Env == "CLAUDE_CODE_OAUTH_TOKEN":
		p.name, p.oauth, kind, prefix = "Claude", true, "OAuth token", agentcreds.ClaudeSubscriptionPrefix
	case c.Host == "api.anthropic.com" && c.Env == "ANTHROPIC_API_KEY":
		p.name, prefix = "Claude", "sk-ant-api"
	case c.Host == "api.openai.com" && c.Env == "OPENAI_API_KEY":
		p.name = "OpenAI"
	default:
		return []Check{{Check: "Gateway token", Status: "info", Detail: c.Host + " · custom credential, reference only"}}
	}
	row := Check{Check: p.name + " token", Status: "ok", Detail: kind + " · gateway reference only"}
	path, ok := strings.CutPrefix(c.URI, "ate-secret://k8s.io/default/")
	parts := strings.Split(path, "/")
	if !ok || len(parts) != 3 || opts.KubeContext == "" {
		if ok && opts.KubeContext == "" {
			row.Detail += " · use --kube-context to check models and usage"
		}
		return []Check{row}
	}
	if len(validation.IsDNS1123Label(parts[0])) != 0 || len(validation.IsDNS1123Subdomain(parts[1])) != 0 || len(validation.IsConfigMapKey(parts[2])) != 0 {
		return []Check{{Check: row.Check, Status: "failed", Detail: "Invalid Kubernetes Secret reference"}}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	token, reason := gatewayToken(ctx, opts.KubeContext, parts)
	if reason != "" {
		return []Check{{Check: row.Check, Status: "unavailable", Detail: kind + " · " + reason}}
	}
	if !strings.HasPrefix(token, prefix) || (p.name == "OpenAI" && strings.HasPrefix(token, "sk-ant-")) {
		return []Check{{Check: row.Check, Status: "failed", Detail: "Secret does not match expected " + kind}}
	}
	p.token = token
	row.Detail = kind + " · Kubernetes Secret"
	return append([]Check{row}, p.inspect(ctx)...)
}

func gatewayToken(ctx context.Context, cluster string, parts []string) (string, string) {
	secrets, err := secretClient(cluster, parts[0])
	if err != nil {
		return "", "cannot load Kubernetes context"
	}
	secret, err := secrets.Get(ctx, parts[1], metav1.GetOptions{})
	if err != nil {
		return "", "cannot read gateway Secret in " + cluster
	}
	token := strings.TrimSpace(string(secret.Data[parts[2]]))
	if token == "" {
		return "", "missing or empty Secret key"
	}
	return token, ""
}
