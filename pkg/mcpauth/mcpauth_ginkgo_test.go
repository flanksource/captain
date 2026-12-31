package mcpauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/oauth2"

	"github.com/flanksource/captain/pkg/aichat"
)

func TestMCPAuth(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "MCP sign-in")
}

const callback = "https://host.example.com/callback"

// provider is an MCP server and its sign-in service. It takes every refresh token
// once and ends the sign-in when one comes back, as many services do.
type provider struct {
	*httptest.Server
	mu         sync.Mutex
	meta       map[string]any
	resource   map[string]any
	open       bool
	registered map[string]any
	clients    int
	exchange   url.Values
	basicUser  string
	issued     int
	renewals   int
	ended      bool
	fail       func(w http.ResponseWriter) bool
	seen       []string
	revoked    url.Values
}

func newProvider() *provider {
	p := &provider{registered: map[string]any{"client_id": "client-1", "token_endpoint_auth_method": "none"}}
	tools := mcpserver.NewMCPServer("books", "1")
	tools.AddTool(mcp.NewTool("greet"), func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("hello"), nil
	})
	handler := mcpserver.NewStreamableHTTPServer(tools)
	mux := http.NewServeMux()
	answer := func(value *map[string]any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(*value) }
	}
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", answer(&p.resource))
	mux.HandleFunc("/.well-known/oauth-authorization-server", answer(&p.meta))
	mux.HandleFunc("/register", func(w http.ResponseWriter, _ *http.Request) {
		p.clients++
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(p.registered)
	})
	mux.HandleFunc("/token", p.token)
	mux.HandleFunc("/revoke", func(_ http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.revoked = r.PostForm
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		p.seen = append(p.seen, token)
		allowed := p.open || token == fmt.Sprintf("access-%d", p.issued)
		p.mu.Unlock()
		if !allowed {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+p.URL+`/.well-known/oauth-protected-resource/mcp", scope="books:read"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})
	p.Server = httptest.NewServer(mux)
	p.resource = map[string]any{"resource": p.URL + "/mcp", "authorization_servers": []string{p.URL}, "scopes_supported": []string{"all"}}
	p.meta = map[string]any{
		"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
		"registration_endpoint": p.URL + "/register", "revocation_endpoint": p.URL + "/revoke",
		"scopes_supported": []string{"offline_access"}, "code_challenge_methods_supported": []string{"S256"},
	}
	DeferCleanup(p.Close)
	return p
}

func (p *provider) token(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = r.ParseForm()
	if p.fail != nil && p.fail(w) {
		return
	}
	refuse := func(code string) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		p.exchange = r.PostForm
		p.basicUser, _, _ = r.BasicAuth()
	case "refresh_token":
		p.renewals++
		if p.ended || r.PostForm.Get("refresh_token") != fmt.Sprintf("refresh-%d", p.issued) || r.PostForm.Get("resource") != p.URL+"/mcp" {
			p.ended = true
			refuse("invalid_grant")
			return
		}
	}
	p.issued++
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": fmt.Sprintf("access-%d", p.issued), "refresh_token": fmt.Sprintf("refresh-%d", p.issued),
		"token_type": "bearer", "expires_in": 3600,
	})
}

// memory is a host's store, whose lock stands for one shared by its servers.
type memory struct {
	mu    sync.Mutex
	lock  sync.Mutex
	grant Grant
}

func (m *memory) Load(context.Context) (Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.grant, nil
}

func (m *memory) Renew(ctx context.Context, renew func(context.Context, Grant) (Grant, error)) (Grant, error) {
	m.lock.Lock()
	defer m.lock.Unlock()
	current, _ := m.Load(ctx)
	next, err := renew(ctx, current)
	if err != nil {
		return Grant{}, err
	}
	if err := ctx.Err(); err != nil {
		return Grant{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.grant = next
	return next, nil
}

var _ = Describe("signing in to an MCP server", func() {
	var (
		ctx    context.Context
		p      *provider
		config Config
	)

	BeforeEach(func() {
		ctx = context.Background()
		p = newProvider()
		config = Config{Name: "Host", RedirectURL: callback, HTTP: p.Client()}
	})

	begin := func() (Flow, url.Values) {
		GinkgoHelper()
		flow, page, err := config.Begin(ctx, p.URL+"/mcp", Client{})
		Expect(err).NotTo(HaveOccurred())
		Expect(page).To(HavePrefix(p.URL + "/authorize?"))
		parsed, err := url.Parse(page)
		Expect(err).NotTo(HaveOccurred())
		return flow, parsed.Query()
	}
	signIn := func() *memory {
		GinkgoHelper()
		flow, _ := begin()
		grant, err := config.Finish(ctx, flow, url.Values{"state": {flow.State}, "code": {"code-1"}})
		Expect(err).NotTo(HaveOccurred())
		return &memory{grant: grant}
	}
	source := func(store Store) Source { return Source{Store: store, HTTP: p.Client()} }
	expire := func(store *memory) { store.grant.ExpiresAt = time.Now() }

	It("requires the host HTTP client for discovery and grant requests", func() {
		store := signIn()
		flow, _ := begin()
		config.HTTP = nil
		_, _, err := config.Begin(ctx, p.URL+"/mcp", Client{})
		Expect(err).To(MatchError(ContainSubstring("HTTP client")))
		_, err = config.Finish(ctx, flow, url.Values{"state": {flow.State}, "code": {"code-1"}})
		Expect(err).To(MatchError(ContainSubstring("HTTP client")))
		expire(store)
		_, err = (Source{Store: store}).Token(ctx, "")
		Expect(err).To(MatchError(ContainSubstring("HTTP client")))
		Expect(store.grant.Revoke(ctx, nil)).To(MatchError(ContainSubstring("HTTP client")))
	})

	It("accepts HTTPS metadata on another origin identifying the MCP server", func() {
		metadata := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(p.resource)
		}))
		DeferCleanup(metadata.Close)
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+metadata.URL+`/resource"`)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		DeferCleanup(target.Close)
		p.resource["resource"] = target.URL
		config.HTTP = metadata.Client()
		flow, _, err := config.Begin(ctx, target.URL+"/mcp", Client{})
		Expect(err).NotTo(HaveOccurred())
		Expect(flow.Resource).To(Equal(target.URL))
	})

	It("returns a metadata timeout even if the root document is missing", func() {
		mux := http.NewServeMux()
		mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusRequestTimeout)
		})
		target := httptest.NewServer(mux)
		DeferCleanup(target.Close)
		_, _, err := config.Begin(ctx, target.URL+"/mcp", Client{})
		Expect(err).To(MatchError(ContainSubstring("HTTP 408")))
	})

	DescribeTable("compares origins by scheme, hostname and effective port", func(resource, address string, matches bool) {
		target, err := url.Parse(address)
		Expect(err).NotTo(HaveOccurred())
		Expect(covers(resource, target)).To(Equal(matches))
	},
		Entry("HTTPS", "https://example.com:443", "https://example.com/mcp", true),
		Entry("HTTP", "http://[::1]", "http://[::1]:80/mcp", true),
		Entry("different ports", "https://example.com", "https://example.com:8443/mcp", false),
		Entry("different schemes", "https://example.com", "http://example.com/mcp", false),
	)

	It("does not redirect a token form or modify the host client", func() {
		var reached bool
		other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
		DeferCleanup(other.Close)
		p.fail = func(w http.ResponseWriter) bool {
			w.Header().Set("Location", other.URL)
			w.WriteHeader(http.StatusTemporaryRedirect)
			return true
		}
		flow, _ := begin()
		_, err := config.Finish(ctx, flow, url.Values{"state": {flow.State}, "code": {"code-1"}})
		Expect(reached).To(BeFalse())
		Expect(err).To(HaveOccurred())
		Expect(config.HTTP.CheckRedirect).To(BeNil())
	})

	It("uses a non-refreshable token until its actual expiry", func() {
		store := signIn()
		store.grant.RefreshToken = ""
		store.grant.ExpiresAt = time.Now().Add(30 * time.Second)
		grant, err := source(store).Token(ctx, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(grant.AccessToken).To(Equal("access-1"))
		expire(store)
		_, err = source(store).Token(ctx, "")
		Expect(err).To(MatchError(ErrSignInEnded))
	})

	It("reuses a short-lived token after renewal and storage", func() {
		store := signIn()
		expire(store)
		calls := 0
		p.fail = func(w http.ResponseWriter) bool {
			calls++
			_, _ = fmt.Fprint(w, `{"access_token":"short","token_type":"bearer","expires_in":30}`)
			return true
		}
		for range 3 {
			grant, err := source(store).Token(ctx, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(grant.AccessToken).To(Equal("short"))
			data, err := json.Marshal(grant)
			Expect(err).NotTo(HaveOccurred())
			store = &memory{}
			Expect(json.Unmarshal(data, &store.grant)).To(Succeed())
		}
		Expect(calls).To(Equal(1))
	})

	It("keeps the rotated refresh token but rejects a repeated refused access token", func() {
		store := signIn()
		p.fail = func(w http.ResponseWriter) bool {
			_, _ = fmt.Fprint(w, `{"access_token":"access-1","token_type":"bearer","refresh_token":"rotated"}`)
			return true
		}
		grant, err := source(store).Token(ctx, "access-1")
		Expect(err).To(HaveOccurred())
		Expect(grant.AccessToken).To(BeEmpty())
		Expect(store.grant.RefreshToken).To(Equal("rotated"))
	})

	It("registers, asks for what the server wants, and proves it began the sign-in", func() {
		flow, query := begin()
		Expect(query).To(Equal(url.Values{
			"response_type": {"code"}, "client_id": {"client-1"}, "redirect_uri": {callback}, "state": {flow.State},
			"code_challenge": {oauth2.S256ChallengeFromVerifier(flow.Verifier)}, "code_challenge_method": {"S256"},
			"resource": {p.URL + "/mcp"}, "scope": {"books:read offline_access"},
		}))

		encoded, err := json.Marshal(flow)
		Expect(err).NotTo(HaveOccurred())
		var kept Flow
		Expect(json.Unmarshal(encoded, &kept)).To(Succeed())
		Expect(kept).To(Equal(flow), "a host keeps it as JSON")
		_, err = config.Finish(ctx, kept, url.Values{"state": {flow.State}, "code": {"code-1"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(p.exchange).To(Equal(url.Values{
			"grant_type": {"authorization_code"}, "code": {"code-1"}, "redirect_uri": {callback},
			"code_verifier": {flow.Verifier}, "resource": {p.URL + "/mcp"}, "client_id": {"client-1"},
		}))
	})

	It("registers once for each sign-in service", func() {
		flow, _ := begin()
		again, _, err := config.Begin(ctx, p.URL+"/mcp", flow.Client)
		Expect(err).NotTo(HaveOccurred())
		Expect(again.Client).To(Equal(flow.Client))
		Expect(p.clients).To(Equal(1))

		elsewhere := flow.Client
		elsewhere.Issuer = "https://elsewhere.example.com"
		_, _, err = config.Begin(ctx, p.URL+"/mcp", elsewhere)
		Expect(err).NotTo(HaveOccurred())
		Expect(p.clients).To(Equal(2))
	})

	It("sends a secret the service insists on the way it wants it", func() {
		p.registered = map[string]any{"client_id": "client-1", "client_secret": "s", "token_endpoint_auth_method": "client_secret_basic"}
		signIn()
		Expect(p.basicUser).To(Equal("client-1"))
		Expect(p.exchange).NotTo(HaveKey("client_secret"))
	})

	DescribeTable("refuses an answer to another sign-in", func(change func(*Flow, url.Values)) {
		flow, _ := begin()
		answer := url.Values{"state": {flow.State}, "code": {"code-1"}}
		change(&flow, answer)
		_, err := config.Finish(ctx, flow, answer)
		Expect(err).To(HaveOccurred())
		Expect(p.exchange).To(BeNil())
	},
		Entry("with another state", func(_ *Flow, answer url.Values) { answer.Set("state", "x") }),
		Entry("without a flow", func(flow *Flow, answer url.Values) { *flow = Flow{}; answer.Set("state", "") }),
		Entry("from another service", func(_ *Flow, answer url.Values) { answer.Set("iss", "https://elsewhere.example.com") }),
		Entry("from a service that left out its name", func(flow *Flow, _ url.Values) { flow.NamesIssuer = true }),
		Entry("that declines", func(_ *Flow, answer url.Values) { answer.Set("error", "access_denied") }),
	)

	DescribeTable("trusts no server that", func(change func(), message string) {
		change()
		_, _, err := config.Begin(ctx, p.URL+"/mcp", Client{})
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(p.clients).To(BeZero())
	},
		Entry("describes another one", func() { p.resource["resource"] = "https://elsewhere.example.com/mcp" }, "metadata is for"),
		Entry("describes a neighbour", func() { p.resource["resource"] = p.URL + "/mc" }, "metadata is for"),
		Entry("names no sign-in service", func() { p.resource["authorization_servers"] = []string{} }, "without saying where"),
		Entry("names one that is another", func() { p.meta["issuer"] = "https://elsewhere.example.com" }, "says it is"),
		Entry("signs in without PKCE", func() { delete(p.meta, "code_challenge_methods_supported") }, "PKCE"),
		Entry("would send tokens in the clear", func() { p.meta["token_endpoint"] = "http://elsewhere.example.com/token" }, "https"),
		Entry("lets nobody register", func() { delete(p.meta, "registration_endpoint") }, ErrNoRegistration.Error()),
	)

	It("leaves a server alone that asks for no sign-in", func() {
		bare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/mcp" {
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		DeferCleanup(bare.Close)
		_, _, err := config.Begin(ctx, bare.URL+"/mcp", Client{})
		Expect(err).To(MatchError(ErrNoSignIn))
	})

	It("calls tools as the person, over an expiry and a token refused early", func() {
		store := signIn()
		client := &http.Client{Transport: Transport{Base: http.DefaultTransport, Source: source(store)}}
		tools := aichat.NewMCPToolProvider(aichat.MCPToolProviderOptions{Servers: []aichat.MCPServer{
			{Name: "books", URL: p.URL + "/mcp", StreamableHTTP: true, HTTPClient: client},
		}})
		DeferCleanup(tools.Close)
		set, err := tools.ToolSet(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(set.Definitions).To(HaveLen(1))
		greet := func() {
			GinkgoHelper()
			result, err := set.Definitions[0].Handler(ctx, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.(*mcp.CallToolResult).Content[0].(mcp.TextContent).Text).To(Equal("hello"))
		}
		greet()
		Expect(p.renewals).To(BeZero())
		expire(store)
		greet()
		Expect(p.renewals).To(Equal(1))
		store.grant.AccessToken = "revoked"
		greet()
		Expect(p.renewals).To(Equal(2))
	})

	It("spends a refresh token once, however many need it", func() {
		store := signIn()
		expire(store)
		var wait sync.WaitGroup
		for range 20 {
			wait.Go(func() {
				defer GinkgoRecover()
				grant, err := source(store).Token(ctx, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(grant.AccessToken).To(Equal("access-2"))
			})
		}
		wait.Wait()
		Expect(p.renewals).To(Equal(1))
	})

	It("keeps the new refresh token when the caller leaves during a renewal", func() {
		store := signIn()
		expire(store)
		leaving, leave := context.WithCancel(ctx)
		p.fail = func(http.ResponseWriter) bool { leave(); return false }
		_, _ = source(store).Token(leaving, "")
		Expect(store.grant.RefreshToken).To(Equal("refresh-2"))
	})

	It("does not take an outage for the end of the sign-in", func() {
		store := signIn()
		expire(store)
		p.fail = func(w http.ResponseWriter) bool { w.WriteHeader(http.StatusBadGateway); return true }
		_, err := source(store).Token(ctx, "")
		Expect(err).To(HaveOccurred())
		Expect(err).NotTo(MatchError(ErrSignInEnded))
		p.fail = nil
		_, err = source(store).Token(ctx, "")
		Expect(err).NotTo(HaveOccurred())
	})

	It("remembers that the sign-in has ended", func() {
		store := signIn()
		expire(store)
		p.ended = true
		for range 2 {
			_, err := source(store).Token(ctx, "")
			Expect(err).To(MatchError(ErrSignInEnded))
		}
		Expect(p.renewals).To(Equal(1))
		Expect(store.grant.RefreshToken).To(BeEmpty())
		Expect(store.grant.Client.ID).To(Equal("client-1"), "for signing in again")
	})

	It("sends the token to no other server", func() {
		var got http.Header
		other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header }))
		DeferCleanup(other.Close)
		client := &http.Client{Transport: Transport{Base: http.DefaultTransport, Source: source(signIn())}}
		_, err := client.Get(other.URL)
		Expect(err).To(MatchError(ContainSubstring("is not for")))
		Expect(got).To(BeNil())
	})

	It("revokes a sign-in nobody wants any more", func() {
		Expect(signIn().grant.Revoke(ctx, p.Client())).To(Succeed())
		Expect(p.revoked.Get("token")).To(Equal("refresh-1"))
	})
})
