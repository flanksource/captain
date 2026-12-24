package substraterun

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/substrate"
	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Check struct {
	Backend string   `json:"backend" pretty:"label=Backend"`
	Check   string   `json:"check" pretty:"label=Check"`
	Status  string   `json:"status" pretty:"label=Status"`
	Detail  string   `json:"detail" pretty:"label=Detail"`
	Models  []string `json:"models,omitempty" pretty:"-"`
	Limit   *Limit   `json:"limit,omitempty" pretty:"-"`
}

type DoctorOptions struct {
	Backend     string
	KubeContext string
	AI          captainconfig.AIDefaults
}

// Doctor checks each configured backend independently so one bad entry cannot hide the rest.
func Doctor(ctx context.Context, defaults captainconfig.SandboxDefaults, opts DoctorOptions) ([]Check, error) {
	name := opts.Backend
	names := slices.Sorted(maps.Keys(defaults.Backends))
	if name != "" {
		if _, found := defaults.Backends[name]; !found {
			return nil, fmt.Errorf("unknown backend %q; run captain substrate list", name)
		}
		names = []string{name}
	}
	var checks []Check
	for _, key := range names {
		backend := defaults.Backends[key]
		kind, _ := api.ParseSandboxKind(backend.Kind)
		if kind != api.SandboxSubstrate {
			if name != "" {
				return nil, fmt.Errorf("backend %q has kind %q, expected substrate", name, backend.Kind)
			}
			continue
		}
		checks = append(checks, checkBackend(ctx, api.SandboxConfig{Name: key, Kind: kind, Options: backend.Options}, opts)...)
	}
	if len(checks) == 0 {
		return nil, fmt.Errorf("no substrate backends configured; run captain substrate configure")
	}
	for _, check := range checks {
		if check.Status == "failed" {
			flags := "-i"
			switch check.Check {
			case "Model credentials", "Egress", "Trust bundle", "Codex Secret", "Codex token", "Claude token", "OpenAI token":
				flags = "--model-only -i"
			}
			return checks, fmt.Errorf("substrate checks failed. Review the reported settings or run captain substrate configure %s --backend-name %q", flags, check.Backend)
		}
	}
	return checks, nil
}

func checkBackend(ctx context.Context, cfg api.SandboxConfig, opts DoctorOptions) []Check {
	var checks []Check
	record := func(label, detail string, err error) {
		row := Check{Backend: cfg.Name, Check: label, Status: "ok", Detail: detail}
		if err != nil {
			row.Status = "failed"
			row.Detail = err.Error()
		}
		checks = append(checks, row)
	}
	decoded, err := decodeOptions(cfg)
	if err != nil {
		record("Configuration", "", err)
		return checks
	}
	options := decoded.client
	record("Configuration", options.Atespace+"/"+options.Template, nil)
	checkModelAccess(decoded, record)
	for _, row := range opts.modelChecks(ctx, decoded) {
		row.Backend = cfg.Name
		checks = append(checks, row)
	}
	var certErr, tokenErr error
	if options.ClientCertFile != "" {
		var detail string
		detail, certErr = checkCertificate(options)
		record("Client certificate", detail, certErr)
	}
	if options.ControlTokenFile != "" {
		var detail string
		detail, tokenErr = checkToken(options.ControlTokenFile)
		record("Control token", detail, tokenErr)
	}
	if certErr != nil {
		return checks
	}
	client, err := substrate.Dial(options)
	if err != nil {
		record("Connection", "", err)
		return checks
	}
	defer func() { _ = client.Close() }()
	record("Environment API", options.EnvAPI, probeEnvironment(ctx, client))
	if tokenErr == nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := client.CheckTemplate(ctx)
		if err != nil {
			err = fmt.Errorf("%s: %w", options.Control, err)
		}
		record("Actor template", options.Control+" · "+options.Atespace+"/"+options.Template, err)
	}
	return checks
}

// Open without egress credentials performs only GetEnvironment. A missing probe ID is expected.
func probeEnvironment(ctx context.Context, client *substrate.Client) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := client.Open(ctx, substrate.Environment{ID: "captain-doctor"})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	return err
}

func checkCertificate(options substrate.Options) (string, error) {
	pair, err := tls.LoadX509KeyPair(options.ClientCertFile, options.ClientKeyFile)
	if err != nil {
		return "", err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return "", err
	}
	if time.Now().Before(leaf.NotBefore) {
		return "", fmt.Errorf("certificate is not valid until %s", leaf.NotBefore.Format(time.RFC3339))
	}
	if !time.Now().Before(leaf.NotAfter) {
		return "", fmt.Errorf("certificate expired %s", leaf.NotAfter.Format(time.RFC3339))
	}
	return "expires " + leaf.NotAfter.Format(time.RFC3339), nil
}

func checkToken(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("empty control token file %s", path)
	}
	// Tokens may be opaque. Only the live template request determines authorization.
	if strings.Count(token, ".") != 2 {
		return "readable", nil
	}
	var claims jwt.RegisteredClaims
	if _, _, err := jwt.NewParser().ParseUnverified(token, &claims); err != nil {
		return "", fmt.Errorf("malformed control token in %s", path)
	}
	if claims.NotBefore != nil && time.Now().Before(claims.NotBefore.Time) {
		return "", fmt.Errorf("token is not valid until %s", claims.NotBefore.UTC().Format(time.RFC3339))
	}
	if claims.ExpiresAt == nil {
		return "readable", nil
	}
	expiry := claims.ExpiresAt.UTC().Format(time.RFC3339)
	if !time.Now().Before(claims.ExpiresAt.Time) {
		return "", fmt.Errorf("token expired %s", expiry)
	}
	return "expires " + expiry, nil
}
