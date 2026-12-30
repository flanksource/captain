package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// renewBefore leaves a token time to be used.
	renewBefore = time.Minute
	// renewTimeout bounds a renewal, which goes on after its caller has left.
	renewTimeout = 30 * time.Second
)

// OAuthError is a sign-in service's refusal.
type OAuthError struct {
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

func (e *OAuthError) Error() string {
	if e.Description == "" {
		return e.Code
	}
	return e.Code + ": " + e.Description
}

// Store keeps one person's grant for one MCP server.
type Store interface {
	Load(ctx context.Context) (Grant, error)
	// Renew calls renew with the stored grant and stores what it returns, unless
	// that is an error. The grant must stay locked in between, against other
	// servers too: many services accept a refresh token once, and end the whole
	// sign-in when they see it again.
	Renew(ctx context.Context, renew func(context.Context, Grant) (Grant, error)) (Grant, error)
}

// Source gives out access tokens of a stored grant, and renews it when needed.
type Source struct {
	Store Store
	HTTP  *http.Client
}

// Token returns a grant whose access token can be used now. A token the MCP server
// has just refused is passed as refused, and is not returned again.
func (s Source) Token(ctx context.Context, refused string) (Grant, error) {
	grant, err := s.Store.Load(ctx)
	if err != nil {
		return Grant{}, fmt.Errorf("load the sign-in to the MCP server: %w", err)
	}
	if !grant.Ended() && !grant.usable(refused) {
		// The service may already have replaced the refresh token when the caller
		// gives up, and the new one must not be lost.
		renewing, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewTimeout)
		defer cancel()
		grant, err = s.Store.Renew(renewing, func(ctx context.Context, current Grant) (Grant, error) {
			if current.Ended() || current.usable(refused) {
				return current, nil
			}
			return current.renew(ctx, s.HTTP)
		})
		if err != nil {
			return Grant{}, fmt.Errorf("renew the sign-in to the MCP server: %w", err)
		}
	}
	if grant.Ended() {
		return Grant{}, ErrSignInEnded
	}
	if refused != "" && grant.AccessToken == refused {
		return Grant{}, errors.New("the sign-in service returned the access token the MCP server refused")
	}
	return grant, nil
}

func (g Grant) usable(refused string) bool {
	var margin time.Duration
	if g.RefreshToken != "" {
		margin = min(renewBefore, g.ExpiresAt.Sub(g.IssuedAt)/2)
	}
	return g.AccessToken != refused && (g.ExpiresAt.IsZero() || time.Until(g.ExpiresAt) > margin)
}

// renew returns the grant without its tokens once the service says that it is
// over, so that the host remembers it instead of asking again.
func (g Grant) renew(ctx context.Context, client *http.Client) (Grant, error) {
	ended := Grant{server: g.server}
	if g.RefreshToken == "" {
		return ended, nil
	}
	renewed, err := g.token(ctx, client, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {g.RefreshToken}})
	var refused *OAuthError
	if errors.As(err, &refused) {
		switch refused.Code {
		case "invalid_grant", "invalid_client", "unauthorized_client":
			return ended, nil
		}
	}
	if err != nil {
		return Grant{}, err
	}
	if renewed.RefreshToken == "" {
		renewed.RefreshToken = g.RefreshToken
	}
	return renewed, nil
}

func (s server) token(ctx context.Context, client *http.Client, form url.Values) (Grant, error) {
	form.Set("resource", s.Resource)
	body, err := s.post(ctx, client, s.TokenURL, form)
	if err != nil {
		return Grant{}, err
	}
	var answer struct {
		OAuthError
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Grant{}, fmt.Errorf("read the sign-in service's answer: %w", err)
	}
	// Some services refuse with HTTP 200.
	if answer.Code != "" {
		return Grant{}, &answer.OAuthError
	}
	if answer.AccessToken == "" || !strings.EqualFold(answer.TokenType, "bearer") {
		return Grant{}, fmt.Errorf("the sign-in service returned no bearer token, but one of type %q", answer.TokenType)
	}
	grant := Grant{server: s, AccessToken: answer.AccessToken, RefreshToken: answer.RefreshToken}
	if answer.ExpiresIn > 0 {
		grant.IssuedAt = time.Now()
		grant.ExpiresAt = grant.IssuedAt.Add(time.Duration(answer.ExpiresIn) * time.Second)
	}
	return grant, nil
}

// post sends a form as the registered client.
func (s server) post(ctx context.Context, client *http.Client, address string, form url.Values) ([]byte, error) {
	basic := s.Client.Secret != "" && s.Client.Basic
	if !basic {
		form.Set("client_id", s.Client.ID)
		if s.Client.Secret != "" {
			form.Set("client_secret", s.Client.Secret)
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basic {
		request.SetBasicAuth(url.QueryEscape(s.Client.ID), url.QueryEscape(s.Client.Secret))
	}
	body, err := send(client, request)
	var status *statusError
	if errors.As(err, &status) {
		var refused OAuthError
		if json.Unmarshal(status.body, &refused) == nil && refused.Code != "" {
			return nil, &refused
		}
	}
	return body, err
}

// Transport adds the token of a grant to requests to its MCP server, and nowhere
// else. When the server refuses a token it is renewed and the request is sent once
// more.
type Transport struct {
	Base   http.RoundTripper
	Source Source
}

func (t Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, used, err := t.send(request, request.Body, "")
	if err != nil || response.StatusCode != http.StatusUnauthorized || request.Body != nil && request.GetBody == nil {
		return response, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxResponse))
	_ = response.Body.Close()
	var body io.ReadCloser
	if request.GetBody != nil {
		if body, err = request.GetBody(); err != nil {
			return nil, err
		}
	}
	response, _, err = t.send(request, body, used)
	return response, err
}

func (t Transport) send(request *http.Request, body io.ReadCloser, refused string) (*http.Response, string, error) {
	grant, err := t.Source.Token(request.Context(), refused)
	if err == nil {
		err = grant.reaches(request.URL)
	}
	if err != nil {
		if body != nil {
			_ = body.Close()
		}
		return nil, "", err
	}
	signed := request.Clone(request.Context())
	signed.Body = body
	signed.Header.Set("Authorization", "Bearer "+grant.AccessToken)
	response, err := t.Base.RoundTrip(signed)
	return response, grant.AccessToken, err
}

func (g Grant) reaches(target *url.URL) error {
	home, err := url.Parse(g.URL)
	if err != nil {
		return err
	}
	if !sameOrigin(home, target) {
		return fmt.Errorf("the sign-in to %s is not for %s", home.Host, target.Host)
	}
	return nil
}
