package mcpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const maxResponse = 1 << 20

// signInService is the part of RFC 8414 metadata a sign-in needs.
type signInService struct {
	Issuer        string   `json:"issuer"`
	Authorization string   `json:"authorization_endpoint"`
	Token         string   `json:"token_endpoint"`
	Registration  string   `json:"registration_endpoint"`
	Revocation    string   `json:"revocation_endpoint"`
	Scopes        []string `json:"scopes_supported"`
	Challenges    []string `json:"code_challenge_methods_supported"`
	NamesIssuer   bool     `json:"authorization_response_iss_parameter_supported"`
}

type discovery struct {
	resource string
	scopes   []string
	service  signInService
}

func (c Config) discover(ctx context.Context, address string) (discovery, error) {
	target, err := secureURL(address)
	if err != nil {
		return discovery{}, fmt.Errorf("MCP server: %w", err)
	}
	challenge, err := c.challenge(ctx, address)
	if err != nil {
		return discovery{}, err
	}
	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
		Scopes   []string `json:"scopes_supported"`
	}
	candidates := []string{wellKnown(target, "oauth-protected-resource"), wellKnown(&url.URL{Scheme: target.Scheme, Host: target.Host}, "oauth-protected-resource")}
	if challenge.metadata != "" {
		if _, err := secureURL(challenge.metadata); err != nil {
			return discovery{}, fmt.Errorf("MCP server metadata: %w", err)
		}
		candidates = []string{challenge.metadata}
	}
	found, err := c.firstJSON(ctx, candidates, &resource)
	switch {
	case err != nil:
		return discovery{}, fmt.Errorf("read the MCP server's metadata: %w", err)
	case !found && !challenge.required:
		return discovery{}, ErrNoSignIn
	case !found || len(resource.Servers) == 0:
		return discovery{}, errors.New("the MCP server asks for a sign-in without saying where")
	case !covers(resource.Resource, target):
		return discovery{}, fmt.Errorf("the MCP server's metadata is for %q", resource.Resource)
	}
	service, err := c.service(ctx, resource.Servers[0])
	if err != nil {
		return discovery{}, err
	}
	scopes := resource.Scopes
	if len(challenge.scopes) > 0 {
		scopes = challenge.scopes
	}
	return discovery{resource: resource.Resource, scopes: scopesFor(scopes, service.Scopes), service: service}, nil
}

type challenge struct {
	required bool
	metadata string
	scopes   []string
}

var challengeParameter = regexp.MustCompile(`(?i)\b(resource_metadata|scope)="([^"]*)"`)

// challenge asks the server for a session without a token, to see whether and how
// it asks for one.
func (c Config) challenge(ctx context.Context, address string) (challenge, error) {
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"captain","version":"1.0.0"}}}`
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(initialize))
	if err != nil {
		return challenge{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response, err := doRequest(c.HTTP, request)
	if err != nil {
		return challenge{}, fmt.Errorf("reach the MCP server: %w", err)
	}
	_ = response.Body.Close()
	if response.StatusCode >= http.StatusInternalServerError {
		return challenge{}, fmt.Errorf("reach the MCP server: HTTP %d", response.StatusCode)
	}
	asked := challenge{required: response.StatusCode == http.StatusUnauthorized}
	for _, header := range response.Header.Values("WWW-Authenticate") {
		for _, parameter := range challengeParameter.FindAllStringSubmatch(header, -1) {
			if strings.EqualFold(parameter[1], "scope") {
				asked.scopes = strings.Fields(parameter[2])
			} else {
				asked.metadata = parameter[2]
			}
		}
	}
	return asked, nil
}

func (c Config) service(ctx context.Context, issuer string) (signInService, error) {
	base, err := secureURL(issuer)
	if err != nil {
		return signInService{}, fmt.Errorf("sign-in service: %w", err)
	}
	var service signInService
	found, err := c.firstJSON(ctx, []string{
		wellKnown(base, "oauth-authorization-server"), wellKnown(base, "openid-configuration"),
		strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration",
	}, &service)
	switch {
	case err != nil:
		return signInService{}, fmt.Errorf("read the metadata of sign-in service %s: %w", issuer, err)
	case !found:
		return signInService{}, fmt.Errorf("sign-in service %s publishes no metadata", issuer)
	case strings.TrimSuffix(service.Issuer, "/") != strings.TrimSuffix(issuer, "/"):
		return signInService{}, fmt.Errorf("sign-in service %s says it is %q", issuer, service.Issuer)
	case !slices.Contains(service.Challenges, "S256"):
		return signInService{}, fmt.Errorf("sign-in service %s does not support PKCE, which protects the sign-in", issuer)
	}
	for name, endpoint := range map[string]string{"sign-in page": service.Authorization, "token endpoint": service.Token} {
		if _, err := secureURL(endpoint); err != nil {
			return signInService{}, fmt.Errorf("%s of %s: %w", name, issuer, err)
		}
	}
	for name, endpoint := range map[string]string{"registration endpoint": service.Registration, "revocation endpoint": service.Revocation} {
		if endpoint == "" {
			continue
		}
		if _, err := secureURL(endpoint); err != nil {
			return signInService{}, fmt.Errorf("%s of %s: %w", name, issuer, err)
		}
	}
	return service, nil
}

func (c Config) register(ctx context.Context, found discovery) (Client, error) {
	if found.service.Registration == "" {
		return Client{}, ErrNoRegistration
	}
	body, err := json.Marshal(map[string]any{
		"client_name": c.Name, "redirect_uris": []string{c.RedirectURL}, "scope": strings.Join(found.scopes, " "),
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	if err != nil {
		return Client{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, found.service.Registration, bytes.NewReader(body))
	if err != nil {
		return Client{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	answer, err := send(c.HTTP, request)
	if err != nil {
		return Client{}, fmt.Errorf("register with %s: %w", found.service.Issuer, err)
	}
	var registered struct {
		ID            string `json:"client_id"`
		Secret        string `json:"client_secret"`
		SecretExpires int64  `json:"client_secret_expires_at"`
		Method        string `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(answer, &registered); err != nil {
		return Client{}, fmt.Errorf("register with %s: %w", found.service.Issuer, err)
	}
	if registered.ID == "" {
		return Client{}, fmt.Errorf("register with %s: it returned no client", found.service.Issuer)
	}
	client := Client{Issuer: found.service.Issuer, RedirectURL: c.RedirectURL, ID: registered.ID}
	// A service may insist on a secret, and one it only mentions must not be sent.
	if registered.Method != "none" {
		client.Secret, client.Basic = registered.Secret, registered.Method != "client_secret_post"
	}
	if client.Secret != "" && registered.SecretExpires > 0 {
		client.SecretExpiresAt = time.Unix(registered.SecretExpires, 0)
	}
	return client, nil
}

// firstJSON decodes the first of addresses that exists. Anything but a missing
// document is an error, so that an outage is not taken for an answer.
func (c Config) firstJSON(ctx context.Context, addresses []string, into any) (bool, error) {
	for _, address := range slices.Compact(addresses) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return false, err
		}
		body, err := send(c.HTTP, request)
		var refused *statusError
		if errors.As(err, &refused) && (refused.status == http.StatusNotFound || refused.status == http.StatusGone) {
			continue
		}
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal(body, into); err != nil {
			return false, fmt.Errorf("%s: %w", address, err)
		}
		return true, nil
	}
	return false, nil
}

type statusError struct {
	status int
	body   []byte
}

func (e *statusError) Error() string { return fmt.Sprintf("HTTP %d", e.status) }

func doRequest(client *http.Client, request *http.Request) (*http.Response, error) {
	if client == nil {
		return nil, errors.New("MCP sign-in requires an HTTP client")
	}
	if request.Header.Get("Content-Type") == "application/x-www-form-urlencoded" {
		// Redirects can replay the entire form, including its credentials.
		local := *client
		local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return local.Do(request)
	}
	return client.Do(request)
}

// send returns the body of a successful answer; any other is a *statusError.
func send(client *http.Client, request *http.Request) ([]byte, error) {
	request.Header.Set("Accept", "application/json")
	response, err := doRequest(client, request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxResponse {
		return nil, fmt.Errorf("the answer is over %d bytes", maxResponse)
	}
	if response.StatusCode/100 != 2 {
		return nil, &statusError{status: response.StatusCode, body: body}
	}
	return body, nil
}

// wellKnown inserts a well-known name between the host and path of base, as RFC
// 8414 and RFC 9728 define it.
func wellKnown(base *url.URL, name string) string {
	return base.Scheme + "://" + base.Host + "/.well-known/" + name + strings.TrimSuffix(base.EscapedPath(), "/")
}

// secureURL refuses an address that would send a secret in the clear. Only this
// machine may be reached without TLS.
func secureURL(address string) (*url.URL, error) {
	parsed, err := url.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("%q is not a web address", address)
	}
	host := parsed.Hostname()
	local := host == "localhost" || net.ParseIP(host).IsLoopback()
	if host == "" || parsed.User != nil || parsed.Fragment != "" || parsed.Scheme != "https" && (parsed.Scheme != "http" || !local) {
		return nil, fmt.Errorf("%q must be an https address without credentials or a fragment", address)
	}
	return parsed, nil
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// covers says whether a resource identifier is for target: the same address, or
// one above it, since many servers name only their host.
func covers(resource string, target *url.URL) bool {
	parsed, err := url.Parse(resource)
	if err != nil || !sameOrigin(parsed, target) {
		return false
	}
	path := strings.TrimSuffix(parsed.Path, "/")
	return target.Path == path || strings.HasPrefix(target.Path, path+"/") || path == ""
}
