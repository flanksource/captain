package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"golang.org/x/oauth2"
)

// Resource is an OAuth protected API with a pre-agreed resource URL and scopes.
type Resource struct {
	service signInService
	scopes  []string
}

// DiscoverResource reads metadata directly for APIs without an MCP initialize endpoint.
// Public clients require the exact resource and same-origin authorization endpoints.
func (c Config) DiscoverResource(ctx context.Context, address string, scopes []string) (Resource, error) {
	target, err := secureURL(address)
	if err != nil {
		return Resource{}, err
	}
	var metadata struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
	}
	found, err := c.firstJSON(ctx, []string{wellKnown(target, "oauth-protected-resource")}, &metadata)
	if err != nil {
		return Resource{}, err
	}
	if !found || metadata.Resource != address || len(metadata.Servers) == 0 {
		return Resource{}, fmt.Errorf("expected resource %q with a sign-in service, got %q", address, metadata.Resource)
	}
	issuer, err := secureURL(metadata.Servers[0])
	if err != nil {
		return Resource{}, err
	}
	service, err := c.service(ctx, metadata.Servers[0])
	if err != nil {
		return Resource{}, err
	}
	for _, endpoint := range []string{service.Authorization, service.Token, service.Registration} {
		if endpoint == "" {
			continue
		}
		u, err := url.Parse(endpoint)
		if err != nil || !sameOrigin(issuer, u) {
			return Resource{}, fmt.Errorf("sign-in service %s names an endpoint elsewhere: %q", issuer, endpoint)
		}
	}
	return Resource{service: service, scopes: scopes}, nil
}

func (r Resource) OAuth(clientID, redirectURL string) *oauth2.Config {
	return &oauth2.Config{ClientID: clientID, RedirectURL: redirectURL, Scopes: r.scopes,
		Endpoint: oauth2.Endpoint{AuthURL: r.service.Authorization, TokenURL: r.service.Token, AuthStyle: oauth2.AuthStyleInParams}}
}

func (c Config) RegisterPublic(ctx context.Context, r Resource) (string, error) {
	client, err := c.register(ctx, discovery{service: r.service, scopes: r.scopes})
	if err != nil {
		return "", err
	}
	if client.Secret != "" {
		return "", errors.New("issuer requires a confidential client")
	}
	return client.ID, nil
}
