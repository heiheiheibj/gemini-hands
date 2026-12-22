// Package oauth is the owner-password authorization server used by Gemini on the web.
package oauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/internal/auth"
	"github.com/luckfu/gemini-hands/internal/i18n"
)

const (
	accessTTL          = 60 * 60
	refreshTTL         = 30 * 24 * 60 * 60
	codeTTL            = 5 * 60
	pendingTTL         = 10 * 60
	maxClients         = 256
	maxPending         = 256
	maxTokens          = 512
	maxApproveAttempts = 5
)

var googleRedirect = regexp.MustCompile(`(?i)^oauth-redirect(?:-[a-z0-9]+)?\.googleusercontent\.com$`)

var allowedHosts = map[string]struct{}{
	"gemini.google.com": {}, "oauth-redirect.googleusercontent.com": {},
	"oauth-redirect-sandbox.googleusercontent.com": {}, "oauth-redirect-test.googleusercontent.com": {},
	"localhost": {}, "127.0.0.1": {}, "::1": {},
}

// Client is a dynamically registered OAuth client.
// Secret is empty for a public client (token_endpoint_auth_method "none").
// A confidential client stores the secret issued at registration; the token
// endpoint accepts it from HTTP Basic or the form body.
type Client struct {
	ID         string   `json:"client_id"`
	Name       string   `json:"client_name,omitempty"`
	Redirects  []string `json:"redirect_uris"`
	AuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	Secret     string   `json:"client_secret,omitempty"`
}

// Code is a one-time authorization code.
type Code struct {
	Code          string   `json:"code"`
	ClientID      string   `json:"client_id"`
	Scopes        []string `json:"scopes"`
	ExpiresAt     float64  `json:"expires_at"`
	RedirectURI   string   `json:"redirect_uri"`
	CodeChallenge string   `json:"code_challenge"`
	Resource      string   `json:"resource"`
	State         string   `json:"state"`
}

// Token is an access or refresh token.
type Token struct {
	Token     string   `json:"token"`
	ClientID  string   `json:"client_id"`
	Scopes    []string `json:"scopes"`
	ExpiresAt int64    `json:"expires_at"`
	Resource  string   `json:"resource"`
}

// Issued is the token endpoint response.
type Issued struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	RefreshToken string `json:"refresh_token"`
}

type pending struct {
	Client    Client
	Scopes    []string
	Redirect  string
	Challenge string
	Resource  string
	State     string
	Expires   float64
	Attempts  int
}

type grace struct {
	Token Token
	Until float64
}

// Error is an OAuth or registration failure.
type Error struct {
	Code, Description string
}

func (e *Error) Error() string { return e.Code + ": " + e.Description }

// Stats is a read-only, secret-free summary of OAuth state for status pages.
type Stats struct {
	ClientCount  int
	LastIssuedAt time.Time
}

// Provider stores clients, approval transactions, and tokens.
type Provider struct {
	mu           sync.Mutex
	OwnerToken   string
	ResourceURLs map[string]struct{}
	ApprovalBase string
	GraceSeconds float64
	StatePath    string
	clients      map[string]Client
	pending      map[string]*pending
	codes        map[string]*Code
	access       map[string]*Token
	refresh      map[string]*Token
	grace        map[string]*grace
	lastIssued   time.Time
}

// New loads persisted clients and tokens when path exists.
func New(owner, approvalBase, statePath string, resources []string) *Provider {
	set := map[string]struct{}{}
	for _, item := range resources {
		set[item] = struct{}{}
	}
	p := &Provider{
		OwnerToken: owner, ResourceURLs: set, ApprovalBase: strings.TrimRight(approvalBase, "/"),
		GraceSeconds: 300, StatePath: statePath,
		clients: map[string]Client{}, pending: map[string]*pending{},
		codes: map[string]*Code{}, access: map[string]*Token{}, refresh: map[string]*Token{},
		grace: map[string]*grace{},
	}
	p.load()
	return p
}

// RedirectAllowed reports whether an OAuth redirect URI may be registered.
func RedirectAllowed(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return parsed.Scheme == "http" || parsed.Scheme == "https"
	}
	if parsed.Scheme != "https" {
		return false
	}
	if _, ok := allowedHosts[host]; ok {
		return true
	}
	return googleRedirect.MatchString(host)
}

// Register stores a client after checking every redirect URI.
func (p *Provider) Register(client Client) (Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if client.ID == "" {
		client.ID = secret(24)
	}
	for _, uri := range client.Redirects {
		if !RedirectAllowed(uri) {
			return Client{}, &Error{"invalid_redirect_uri", "Redirect host is not allowed: " + uri}
		}
	}
	if _, ok := p.clients[client.ID]; !ok && len(p.clients) >= maxClients {
		p.pruneLocked()
		if !p.evictIdle() {
			return Client{}, &Error{"invalid_client_metadata", "Client registration limit reached"}
		}
	}
	p.clients[client.ID] = client
	p.saveLocked()
	return client, nil
}

// Authorize starts an approval transaction and returns the approval page URL.
func (p *Provider) Authorize(client Client, redirect, challenge, resource, state string, scopes []string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !RedirectAllowed(redirect) {
		return "", &Error{"invalid_request", "Redirect host is not allowed"}
	}
	if len(client.Redirects) > 0 && !containsURI(client.Redirects, redirect) {
		return "", &Error{"invalid_request", "Redirect URI is not registered for this client"}
	}
	if resource != "" {
		if _, ok := p.ResourceURLs[resource]; !ok {
			return "", &Error{"invalid_target", "Unknown OAuth resource"}
		}
	}
	p.prunePendingLocked()
	if len(p.pending) >= maxPending {
		return "", &Error{"temporarily_unavailable", "Too many pending authorization requests; try again later"}
	}
	txn := secret(24)
	if len(scopes) == 0 {
		scopes = []string{"gemini-hands"}
	}
	p.pending[txn] = &pending{
		Client: client, Scopes: scopes, Redirect: redirect, Challenge: challenge,
		Resource: resource, State: state, Expires: float64(time.Now().Unix()) + pendingTTL,
	}
	return p.ApprovalBase + "/oauth/approve?txn=" + url.QueryEscape(txn), nil
}

// ApprovalPage is the owner password form.
func (p *Provider) ApprovalPage(txn, message string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prunePendingLocked()
	item := p.pending[txn]
	if item == nil {
		return "<!doctype html><meta charset=\"utf-8\"><p>" + html.EscapeString(i18n.T("oauth.expired", nil)) + "</p>"
	}
	label := item.Client.Name
	if label == "" {
		label = item.Client.ID
	}
	if label == "" {
		label = "Unknown client"
	}
	errHTML := ""
	if message != "" {
		errHTML = "<p>" + html.EscapeString(message) + "</p>"
	}
	return "<!doctype html><meta charset=\"utf-8\"><title>" + html.EscapeString(i18n.T("oauth.title", nil)) + "</title><main><h1>" +
		html.EscapeString(i18n.T("oauth.title", nil)) + "</h1>" + errHTML +
		"<dl><dt>Client</dt><dd><code>" + html.EscapeString(label) + "</code></dd><dt>Redirect</dt><dd><code>" +
		html.EscapeString(item.Redirect) + "</code></dd><dt>Scopes</dt><dd><code>" +
		html.EscapeString(strings.Join(item.Scopes, " ")) + "</code></dd></dl><p>" +
		html.EscapeString(i18n.T("oauth.hint", nil)) + " <code>gemini-hands password</code></p><form method=\"post\"><input type=\"hidden\" name=\"txn\" value=\"" +
		html.EscapeString(txn) + "\"><label>" + html.EscapeString(i18n.T("oauth.password", nil)) +
		" <input name=\"owner_token\" type=\"password\" autofocus required></label><button type=\"submit\">" +
		html.EscapeString(i18n.T("oauth.approve", nil)) + "</button></form></main>"
}

// Approve checks the owner password and returns the redirect with the code.
func (p *Provider) Approve(txn, password string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prunePendingLocked()
	item := p.pending[txn]
	if item == nil {
		return "", &Error{"invalid_request", "Unknown approval request"}
	}
	if !auth.Match(password, p.OwnerToken) {
		item.Attempts++
		if item.Attempts >= maxApproveAttempts {
			delete(p.pending, txn)
			return "", &Error{"access_denied", "Too many failed attempts; start authorization again"}
		}
		return "", &Error{"access_denied", "The owner password was not accepted"}
	}
	delete(p.pending, txn)
	p.pruneCodesLocked()
	code := secret(32)
	p.codes[code] = &Code{
		Code: code, ClientID: item.Client.ID, Scopes: item.Scopes,
		ExpiresAt: float64(time.Now().Unix()) + codeTTL, RedirectURI: item.Redirect,
		CodeChallenge: item.Challenge, Resource: item.Resource, State: item.State,
	}
	q := url.Values{}
	q.Set("code", code)
	if item.State != "" {
		q.Set("state", item.State)
	}
	sep := "?"
	if strings.Contains(item.Redirect, "?") {
		sep = "&"
	}
	return item.Redirect + sep + q.Encode(), nil
}

// ExchangeCode turns a code into tokens. verifier is required when a challenge was stored.
func (p *Provider) ExchangeCode(clientID, code, verifier string) (*Issued, error) {
	return p.ExchangeCodeWithRedirect(clientID, code, verifier, "")
}

// ExchangeCodeWithRedirect turns a code into tokens and verifies redirectURI when supplied.
func (p *Provider) ExchangeCodeWithRedirect(clientID, code, verifier, redirectURI string) (*Issued, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	found := p.codes[code]
	if found == nil || found.ExpiresAt < float64(time.Now().Unix()) || found.ClientID != clientID {
		return nil, &Error{"invalid_grant", "Unknown authorization code"}
	}
	if redirectURI != "" && found.RedirectURI != "" && redirectURI != found.RedirectURI {
		delete(p.codes, code)
		return nil, &Error{"invalid_grant", "Redirect URI mismatch"}
	}
	if found.CodeChallenge != "" && !pkce(found.CodeChallenge, verifier) {
		delete(p.codes, code)
		return nil, &Error{"invalid_grant", "PKCE verification failed"}
	}
	delete(p.codes, code)
	return p.issueLocked(clientID, found.Scopes, found.Resource), nil
}

// ExchangeRefresh rotates a refresh token. The previous token stays valid during the grace window.
func (p *Provider) ExchangeRefresh(clientID, refresh string, scopes []string) (*Issued, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	found := p.loadRefreshLocked(clientID, refresh)
	if found == nil {
		return nil, &Error{"invalid_grant", "Unknown refresh token"}
	}
	until := float64(time.Now().Unix()) + p.GraceSeconds
	if existing := p.grace[refresh]; existing != nil {
		until = existing.Until
	}
	delete(p.refresh, refresh)
	p.grace[refresh] = &grace{Token: *found, Until: until}
	use := scopes
	if len(use) == 0 {
		use = found.Scopes
	}
	return p.issueLocked(clientID, use, found.Resource), nil
}

// ValidAccess reports whether a bearer token is current.
func (p *Provider) ValidAccess(token string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	found := p.access[token]
	if found == nil {
		return false
	}
	if found.ExpiresAt < time.Now().Unix() {
		delete(p.access, token)
		return false
	}
	return true
}

// AccessClient returns the OAuth client id of a current access token.
// Static bearer tokens are not access tokens and return false.
func (p *Provider) AccessClient(token string) (string, bool) {
	if p == nil || token == "" {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	found := p.access[token]
	if found == nil || found.ClientID == "" {
		return "", false
	}
	if found.ExpiresAt < time.Now().Unix() {
		delete(p.access, token)
		return "", false
	}
	return found.ClientID, true
}

// Client returns a registered client.
func (p *Provider) Client(id string) (Client, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.clients[id]
	return c, ok
}

// Stats returns a secret-free snapshot of registered clients and the latest token issue time.
func (p *Provider) Stats() Stats {
	if p == nil {
		return Stats{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	last := p.lastIssued
	for _, tok := range p.access {
		if tok != nil && tok.ExpiresAt > accessTTL {
			issued := time.Unix(tok.ExpiresAt-accessTTL, 0)
			if issued.After(last) {
				last = issued
			}
		}
	}
	return Stats{
		ClientCount:  len(p.clients),
		LastIssuedAt: last,
	}
}

func (p *Provider) loadRefreshLocked(clientID, token string) *Token {
	p.dropGraceLocked()
	if found := p.refresh[token]; found != nil {
		if found.ClientID != clientID || (found.ExpiresAt > 0 && found.ExpiresAt < time.Now().Unix()) {
			return nil
		}
		return found
	}
	if previous := p.grace[token]; previous != nil && previous.Until >= float64(time.Now().Unix()) && previous.Token.ClientID == clientID {
		return &previous.Token
	}
	return nil
}

func (p *Provider) issueLocked(clientID string, scopes []string, resource string) *Issued {
	p.pruneTokensLocked()
	access := secret(32)
	refresh := secret(32)
	now := time.Now().Unix()
	p.lastIssued = time.Unix(now, 0)
	p.access[access] = &Token{Token: access, ClientID: clientID, Scopes: scopes, ExpiresAt: now + accessTTL, Resource: resource}
	p.refresh[refresh] = &Token{Token: refresh, ClientID: clientID, Scopes: scopes, ExpiresAt: now + refreshTTL, Resource: resource}
	p.saveLocked()
	return &Issued{AccessToken: access, TokenType: "Bearer", ExpiresIn: accessTTL, Scope: strings.Join(scopes, " "), RefreshToken: refresh}
}

func (p *Provider) evictIdle() bool {
	active := map[string]struct{}{}
	for _, item := range p.access {
		active[item.ClientID] = struct{}{}
	}
	for _, item := range p.refresh {
		active[item.ClientID] = struct{}{}
	}
	for _, item := range p.grace {
		active[item.Token.ClientID] = struct{}{}
	}
	for _, item := range p.codes {
		active[item.ClientID] = struct{}{}
	}
	for _, item := range p.pending {
		active[item.Client.ID] = struct{}{}
	}
	for id := range p.clients {
		if _, ok := active[id]; !ok {
			delete(p.clients, id)
			return true
		}
	}
	return false
}

func (p *Provider) pruneLocked() {
	p.prunePendingLocked()
	p.pruneCodesLocked()
	p.pruneTokensLocked()
}

func (p *Provider) prunePendingLocked() {
	now := float64(time.Now().Unix())
	for key, item := range p.pending {
		if item.Expires < now {
			delete(p.pending, key)
		}
	}
}

func (p *Provider) pruneCodesLocked() {
	now := float64(time.Now().Unix())
	for key, item := range p.codes {
		if item.ExpiresAt < now {
			delete(p.codes, key)
		}
	}
}

func (p *Provider) pruneTokensLocked() {
	now := time.Now().Unix()
	for _, store := range []map[string]*Token{p.access, p.refresh} {
		for key, item := range store {
			if item.ExpiresAt > 0 && item.ExpiresAt < now {
				delete(store, key)
			}
		}
		for len(store) >= maxTokens {
			for key := range store {
				delete(store, key)
				break
			}
		}
	}
	p.dropGraceLocked()
}

func (p *Provider) dropGraceLocked() {
	now := float64(time.Now().Unix())
	for key, item := range p.grace {
		if item.Until < now {
			delete(p.grace, key)
		}
	}
}

func (p *Provider) load() {
	if p.StatePath == "" {
		return
	}
	data, err := os.ReadFile(p.StatePath)
	if err != nil {
		return
	}
	// Decode each section on its own. A Python oauth.json carries extra client
	// fields and token expires_at values that are floats, strings, or null. One
	// bad token must not throw away the clients.
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil {
		return
	}
	p.loadClients(root["clients"])
	p.loadTokenMap(root["access_tokens"], p.access)
	p.loadTokenMap(root["refresh_tokens"], p.refresh)
}

func (p *Provider) loadClients(raw json.RawMessage) {
	clients := objectMap(raw)
	for id, blob := range clients {
		client, ok := decodeClient(id, blob)
		if !ok {
			continue
		}
		p.clients[id] = client
	}
}

func (p *Provider) loadTokenMap(raw json.RawMessage, dest map[string]*Token) {
	tokens := objectMap(raw)
	now := time.Now().Unix()
	for key, blob := range tokens {
		tok, ok := decodeToken(key, blob)
		if !ok {
			continue
		}
		if tok.ExpiresAt > 0 && tok.ExpiresAt < now {
			continue
		}
		dest[key] = tok
	}
}

func objectMap(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var objects map[string]json.RawMessage
	if json.Unmarshal(raw, &objects) != nil {
		return nil
	}
	return objects
}

func decodeClient(id string, blob json.RawMessage) (Client, bool) {
	var loose map[string]any
	if json.Unmarshal(blob, &loose) != nil {
		return Client{}, false
	}
	client := Client{ID: id}
	if value, ok := loose["client_id"].(string); ok && value != "" {
		client.ID = value
	}
	if value, ok := loose["client_name"].(string); ok {
		client.Name = value
	}
	if value, ok := loose["token_endpoint_auth_method"].(string); ok {
		client.AuthMethod = value
	}
	if value, ok := loose["client_secret"].(string); ok {
		client.Secret = value
	}
	switch uris := loose["redirect_uris"].(type) {
	case []any:
		for _, item := range uris {
			if text, ok := item.(string); ok && text != "" {
				client.Redirects = append(client.Redirects, text)
			}
		}
	case string:
		if uris != "" {
			client.Redirects = []string{uris}
		}
	}
	if client.ID == "" {
		return Client{}, false
	}
	return client, true
}

func decodeToken(key string, blob json.RawMessage) (*Token, bool) {
	var loose map[string]json.RawMessage
	if json.Unmarshal(blob, &loose) != nil {
		return nil, false
	}
	tok := &Token{Token: key}
	if raw, ok := loose["token"]; ok {
		var text string
		if json.Unmarshal(raw, &text) == nil && text != "" {
			tok.Token = text
		}
	}
	if raw, ok := loose["client_id"]; ok {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			tok.ClientID = text
		}
	}
	if raw, ok := loose["resource"]; ok {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			tok.Resource = text
		}
	}
	if raw, ok := loose["scopes"]; ok {
		scopes, ok := decodeScopes(raw)
		if !ok {
			return nil, false
		}
		tok.Scopes = scopes
	}
	if raw, ok := loose["expires_at"]; ok {
		expires, ok := decodeExpires(raw)
		if !ok {
			return nil, false
		}
		tok.ExpiresAt = expires
	} else {
		tok.ExpiresAt = time.Now().Unix() + refreshTTL
	}
	return tok, true
}

func decodeScopes(raw json.RawMessage) ([]string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list, true
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.Fields(text), true
	}
	return nil, false
}

// decodeExpires accepts the shapes Python's oauth.json actually contains:
// an int, a float (including 123.0), a numeric string, an RFC3339 timestamp, or null.
func decodeExpires(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return time.Now().Unix() + refreshTTL, true
	}
	var whole int64
	if json.Unmarshal(raw, &whole) == nil {
		return whole, true
	}
	var number float64
	if json.Unmarshal(raw, &number) == nil {
		return int64(number), true
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return 0, false
	}
	if whole, err := strconv.ParseInt(text, 10, 64); err == nil {
		return whole, true
	}
	if number, err := strconv.ParseFloat(text, 64); err == nil {
		return int64(number), true
	}
	if stamp, err := time.Parse(time.RFC3339, text); err == nil {
		return stamp.Unix(), true
	}
	return 0, false
}

func (p *Provider) saveLocked() {
	if p.StatePath == "" {
		return
	}
	payload := map[string]any{"clients": p.clients, "access_tokens": p.access, "refresh_tokens": p.refresh}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	body = append(body, '\n')
	_ = os.MkdirAll(filepath.Dir(p.StatePath), 0o700)
	temp := p.StatePath + ".tmp"
	if os.WriteFile(temp, body, 0o600) != nil {
		return
	}
	_ = os.Rename(temp, p.StatePath)
}

func containsURI(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func pkce(challenge, verifier string) bool {
	if verifier == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return hmac.Equal([]byte(got), []byte(challenge))
}

func secret(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}
