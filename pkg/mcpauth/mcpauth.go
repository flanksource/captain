// Package mcpauth signs a person in to an MCP server that asks for OAuth, and
// keeps that sign-in usable. It follows the MCP authorization specification:
// protected resource metadata (RFC 9728), authorization server metadata (RFC
// 8414), dynamic client registration (RFC 7591), PKCE, and resource indicators
// (RFC 8707).
//
// The package stores nothing. A host keeps the Flow while the person is away
// signing in, and the Grant afterwards; both hold secrets and must be encrypted
// at rest. Its HTTP client decides which addresses may be reached, which matters
// when the server's address comes from someone the host does not trust.
package mcpauth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

var (
	// ErrNoSignIn means the server does not ask for a sign-in.
	ErrNoSignIn = errors.New("the MCP server does not ask for a sign-in")
	// ErrNoRegistration means the host has no client at the server's sign-in
	// service and cannot register one.
	ErrNoRegistration = errors.New("the MCP server's sign-in service does not let apps register themselves")
	// ErrSignInEnded means the grant can no longer be renewed, so the person has
	// to sign in again. Any other error is worth trying again.
	ErrSignInEnded = errors.New("the sign-in to the MCP server has ended")
)

// Config is the host as an OAuth client.
type Config struct {
	// Name is what the sign-in service calls the host.
	Name        string
	RedirectURL string
	// HTTP is required for network requests. A nil client returns an error.
	HTTP *http.Client
}

// Client is a registration with one sign-in service.
type Client struct {
	Issuer      string `json:"issuer"`
	RedirectURL string `json:"redirectUrl"`
	ID          string `json:"id"`
	Secret      string `json:"secret,omitempty"`
	// Basic sends the secret as HTTP basic authentication instead of in the form.
	Basic bool `json:"basic,omitempty"`
	// SecretExpiresAt is zero for a secret that does not expire.
	SecretExpiresAt time.Time `json:"secretExpiresAt,omitzero"`
}

func (c Client) usable(issuer, redirectURL string) bool {
	return c.ID != "" && c.Issuer == issuer && c.RedirectURL == redirectURL &&
		(c.SecretExpiresAt.IsZero() || time.Now().Before(c.SecretExpiresAt))
}

// server is what both a sign-in and its renewal need to know.
type server struct {
	// URL is the MCP server, the only place its tokens are sent.
	URL string `json:"url"`
	// Resource is what the server calls itself, which its tokens are asked for.
	Resource  string `json:"resource"`
	TokenURL  string `json:"tokenUrl"`
	RevokeURL string `json:"revokeUrl,omitempty"`
	Client    Client `json:"client"`
}

// Flow is a sign-in under way.
type Flow struct {
	server
	State    string `json:"state"`
	Verifier string `json:"verifier"`
	// NamesIssuer says the sign-in service always names itself in its answer.
	NamesIssuer bool `json:"namesIssuer,omitempty"`
}

// Grant is a finished sign-in. One without a refresh token lasts as long as its
// access token.
type Grant struct {
	server
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken,omitempty"`
	// ExpiresAt is zero when the sign-in service did not say.
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	// IssuedAt anchors the renewal margin to the original token lifetime.
	IssuedAt time.Time `json:"issuedAt,omitzero"`
}

// Ended says that the person has to sign in again.
func (g Grant) Ended() bool { return g.AccessToken == "" }

// Begin finds the sign-in service of the MCP server at address and returns where
// to send the person. A client from an earlier sign-in, or one registered by hand,
// is used again when it belongs to that service; otherwise the host registers.
func (c Config) Begin(ctx context.Context, address string, earlier Client) (Flow, string, error) {
	found, err := c.discover(ctx, address)
	if err != nil {
		return Flow{}, "", err
	}
	service := found.service
	client := earlier
	if !client.usable(service.Issuer, c.RedirectURL) {
		if client, err = c.register(ctx, found); err != nil {
			return Flow{}, "", err
		}
	}
	flow := Flow{
		server: server{URL: address, Resource: found.resource, TokenURL: service.Token, RevokeURL: service.Revocation, Client: client},
		State:  oauth2.GenerateVerifier(), Verifier: oauth2.GenerateVerifier(), NamesIssuer: service.NamesIssuer,
	}
	page, err := url.Parse(service.Authorization)
	if err != nil {
		return Flow{}, "", fmt.Errorf("sign-in page of %s: %w", service.Issuer, err)
	}
	query := page.Query()
	for name, value := range map[string]string{
		"response_type": "code", "client_id": client.ID, "redirect_uri": c.RedirectURL, "state": flow.State,
		"code_challenge": oauth2.S256ChallengeFromVerifier(flow.Verifier), "code_challenge_method": "S256",
		"resource": flow.Resource, "scope": strings.Join(found.scopes, " "),
	} {
		if value != "" {
			query.Set(name, value)
		}
	}
	page.RawQuery = query.Encode()
	return flow, page.String(), nil
}

// Finish exchanges the answer the sign-in service sent the person back with. The
// host must have checked that the browser is the one that began the flow.
func (c Config) Finish(ctx context.Context, flow Flow, answer url.Values) (Grant, error) {
	if flow.State == "" || subtle.ConstantTimeCompare([]byte(answer.Get("state")), []byte(flow.State)) != 1 {
		return Grant{}, errors.New("this is not the answer to the sign-in that was started")
	}
	// Another service's answer must not have its code sent to this one (RFC 9207).
	if issuer := answer.Get("iss"); (issuer != "" || flow.NamesIssuer) && issuer != flow.Client.Issuer {
		return Grant{}, fmt.Errorf("the answer comes from %q, not from %q", issuer, flow.Client.Issuer)
	}
	if code := answer.Get("error"); code != "" {
		return Grant{}, &OAuthError{Code: code, Description: answer.Get("error_description")}
	}
	if answer.Get("code") == "" {
		return Grant{}, errors.New("the sign-in service sent no code")
	}
	return flow.token(ctx, c.HTTP, url.Values{
		"grant_type": {"authorization_code"}, "code": {answer.Get("code")},
		"redirect_uri": {flow.Client.RedirectURL}, "code_verifier": {flow.Verifier},
	})
}

// Revoke tells the sign-in service that the grant is no longer wanted. A service
// that offers no way to is not an error.
func (g Grant) Revoke(ctx context.Context, client *http.Client) error {
	token, hint := g.RefreshToken, "refresh_token"
	if token == "" {
		token, hint = g.AccessToken, "access_token"
	}
	if token == "" || g.RevokeURL == "" {
		return nil
	}
	_, err := g.post(ctx, client, g.RevokeURL, url.Values{"token": {token}, "token_type_hint": {hint}})
	if err != nil {
		return fmt.Errorf("revoke the sign-in to the MCP server: %w", err)
	}
	return nil
}

// scopesFor are the scopes the server asks for, with the one for renewing the
// sign-in where the service has it.
func scopesFor(wanted, supported []string) []string {
	const offline = "offline_access"
	scopes := slices.Clone(wanted)
	if slices.Contains(supported, offline) && !slices.Contains(scopes, offline) {
		scopes = append(scopes, offline)
	}
	return scopes
}
