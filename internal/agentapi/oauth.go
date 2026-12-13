package agentapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/actions"
	"github.com/Bermos/upstreamr/internal/api"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/secrets"
	"github.com/Bermos/upstreamr/internal/store"
)

// OAuth 2.1 authorization server for MCP connectors (design 12.1):
// dynamic client registration, authorization code with PKCE S256 and a
// consent page in the dashboard, and rotating refresh tokens. Access
// tokens are ordinary agent tokens of kind oauth_access.

const (
	accessTTL  = time.Hour
	refreshTTL = 30 * 24 * time.Hour
	codeTTL    = 10 * time.Minute
)

func (e *Ext) base() string { return strings.TrimRight(e.PublicURL, "/") }

func (e *Ext) oauthRoutes(mux *http.ServeMux, s *api.Server) {
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", e.asMetadata)
	mux.HandleFunc("GET /.well-known/openid-configuration", e.asMetadata)
	mux.HandleFunc("POST /oauth/register", e.register)
	mux.HandleFunc("GET /oauth/authorize", e.authorize)
	mux.HandleFunc("POST /oauth/token", e.token)
	mux.Handle("GET /api/oauth/client", s.Authed(e.clientInfo))
	mux.Handle("POST /api/oauth/approve", s.Authed(e.approve))
}

func (e *Ext) asMetadata(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	api.WriteJSON(w, http.StatusOK, map[string]any{
		"issuer":                                e.base(),
		"authorization_endpoint":                e.base() + "/oauth/authorize",
		"token_endpoint":                        e.base() + "/oauth/token",
		"registration_endpoint":                 e.base() + "/oauth/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      domain.AllScopes,
	})
}

func oauthErr(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Cache-Control", "no-store")
	api.WriteJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

// validRedirect allows https URLs and loopback http URLs (native clients).
func validRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	h := u.Hostname()
	return u.Scheme == "http" && (h == "localhost" || h == "127.0.0.1" || h == "::1")
}

func (e *Ext) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := api.ReadJSON(r, &in); err != nil {
		oauthErr(w, http.StatusBadRequest, "invalid_client_metadata", "body must be JSON")
		return
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 10 {
		oauthErr(w, http.StatusBadRequest, "invalid_redirect_uri", "one to ten redirect_uris are required")
		return
	}
	for _, u := range in.RedirectURIs {
		if !validRedirect(u) {
			oauthErr(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect URIs must be https or loopback http: "+u)
			return
		}
	}
	name := strings.TrimSpace(in.ClientName)
	if name == "" {
		name = "MCP client"
	}
	if len(name) > 100 {
		name = name[:100]
	}
	c := &domain.OAuthClient{Name: name, RedirectURIs: in.RedirectURIs}
	if err := e.Store.OAuth().CreateClient(r.Context(), c); err != nil {
		oauthErr(w, http.StatusInternalServerError, "server_error", "could not register client")
		return
	}
	api.WriteJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  c.ID,
		"client_name":                c.Name,
		"redirect_uris":              c.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"client_id_issued_at":        c.CreatedAt.Unix(),
	})
}

// authorize validates the request and hands it to the dashboard's consent
// page, which requires a signed-in developer.
func (e *Ext) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c, err := e.Store.OAuth().GetClient(r.Context(), q.Get("client_id"))
	if err != nil {
		http.Error(w, "unknown client_id", http.StatusBadRequest)
		return
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" && len(c.RedirectURIs) == 1 {
		redirect = c.RedirectURIs[0]
	}
	if !slices.Contains(c.RedirectURIs, redirect) {
		http.Error(w, "redirect_uri is not registered for this client", http.StatusBadRequest)
		return
	}
	fail := func(code, desc string) {
		u, _ := url.Parse(redirect)
		v := u.Query()
		v.Set("error", code)
		v.Set("error_description", desc)
		if st := q.Get("state"); st != "" {
			v.Set("state", st)
		}
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	if q.Get("response_type") != "code" {
		fail("unsupported_response_type", "only code is supported")
		return
	}
	if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		fail("invalid_request", "PKCE with S256 is required")
		return
	}
	if _, err := CheckScopes(strings.Fields(q.Get("scope"))); err != nil {
		fail("invalid_scope", err.Error())
		return
	}
	q.Set("redirect_uri", redirect)
	http.Redirect(w, r, "/connect?"+q.Encode(), http.StatusFound)
}

func (e *Ext) clientInfo(w http.ResponseWriter, r *http.Request) {
	c, err := e.Store.OAuth().GetClient(r.Context(), r.URL.Query().Get("client_id"))
	if err != nil {
		api.WriteErr(w, store.ErrNotFound)
		return
	}
	hosts := []string{}
	for _, u := range c.RedirectURIs {
		if p, err := url.Parse(u); err == nil {
			hosts = append(hosts, p.Host)
		}
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{"id": c.ID, "name": c.Name, "redirect_hosts": hosts, "scopes": domain.AllScopes})
}

func (e *Ext) approve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := api.P(r)
	var in struct {
		ClientID      string   `json:"client_id"`
		RedirectURI   string   `json:"redirect_uri"`
		CodeChallenge string   `json:"code_challenge"`
		State         string   `json:"state"`
		Resource      string   `json:"resource"`
		Scopes        []string `json:"scopes"`
		AgentID       string   `json:"agent_id"`
		NewAgent      *struct {
			Name       string `json:"name"`
			ClientKind string `json:"client_kind"`
		} `json:"new_agent"`
		Deny bool `json:"deny"`
	}
	if err := api.ReadJSON(r, &in); err != nil {
		api.WriteErr(w, err)
		return
	}
	c, err := e.Store.OAuth().GetClient(ctx, in.ClientID)
	if err != nil || !slices.Contains(c.RedirectURIs, in.RedirectURI) {
		api.WriteErr(w, &actions.UserError{Msg: "unknown client or redirect URI"})
		return
	}
	u, _ := url.Parse(in.RedirectURI)
	v := u.Query()
	if in.State != "" {
		v.Set("state", in.State)
	}
	if in.Deny {
		v.Set("error", "access_denied")
		u.RawQuery = v.Encode()
		api.WriteJSON(w, http.StatusOK, map[string]string{"redirect": u.String()})
		return
	}
	if in.CodeChallenge == "" {
		api.WriteErr(w, &actions.UserError{Msg: "code_challenge missing"})
		return
	}
	scopes, err := CheckScopes(in.Scopes)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	var agent *domain.Agent
	switch {
	case in.NewAgent != nil:
		kind := domain.ClientKind(in.NewAgent.ClientKind)
		if kind == "" {
			kind = domain.ClientClaudeProject
		}
		name := strings.TrimSpace(in.NewAgent.Name)
		if name == "" {
			name = c.Name
		}
		agent = &domain.Agent{WorkspaceID: p.Workspace.ID, Name: name, ClientKind: kind, Delivery: defaultDelivery(kind)}
		if err := e.Store.Agents().Create(ctx, agent); err != nil {
			api.WriteErr(w, err)
			return
		}
	default:
		agent, err = e.Store.Agents().Get(ctx, in.AgentID)
		if err != nil || agent.WorkspaceID != p.Workspace.ID {
			api.WriteErr(w, &actions.UserError{Msg: "choose an agent"})
			return
		}
	}
	raw := secrets.RandomToken("")
	code := &domain.OAuthCode{CodeHash: secrets.Hash(raw), WorkspaceID: p.Workspace.ID, ClientID: c.ID, AgentID: agent.ID, RedirectURI: in.RedirectURI, Challenge: in.CodeChallenge, Scopes: scopes, Resource: in.Resource, ExpiresAt: time.Now().Add(codeTTL)}
	if err := e.Store.OAuth().PutCode(ctx, code); err != nil {
		api.WriteErr(w, err)
		return
	}
	e.audit(ctx, p.Workspace.ID, "oauth.approved", map[string]any{"client": c.ID, "client_name": c.Name, "agent": agent.ID, "scopes": scopes, "by": api.By(r)})
	v.Set("code", raw)
	v.Set("iss", e.base())
	u.RawQuery = v.Encode()
	api.WriteJSON(w, http.StatusOK, map[string]string{"redirect": u.String()})
}

func pkceOK(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

func (e *Ext) token(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		oauthErr(w, http.StatusBadRequest, "invalid_request", "form body required")
		return
	}
	f := r.PostForm
	clientID := f.Get("client_id")
	switch f.Get("grant_type") {
	case "authorization_code":
		code, err := e.Store.OAuth().TakeCode(ctx, secrets.Hash(f.Get("code")))
		if err != nil || time.Now().After(code.ExpiresAt) {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "unknown or expired code")
			return
		}
		if code.ClientID != clientID || code.RedirectURI != f.Get("redirect_uri") {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "client or redirect_uri mismatch")
			return
		}
		if !pkceOK(f.Get("code_verifier"), code.Challenge) {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed")
			return
		}
		if res := f.Get("resource"); res != "" && code.Resource != "" && res != code.Resource {
			oauthErr(w, http.StatusBadRequest, "invalid_target", "resource mismatch")
			return
		}
		e.issue(w, r, code.WorkspaceID, code.AgentID, clientID, code.Scopes)
	case "refresh_token":
		old, err := e.Store.Tokens().GetByHash(ctx, secrets.Hash(f.Get("refresh_token")))
		if err != nil || old.Kind != "oauth_refresh" || !old.RevokedAt.IsZero() || time.Now().After(old.ExpiresAt) || old.ClientID != clientID {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", "unknown, expired or revoked refresh token")
			return
		}
		// rotation: the old refresh token is spent
		if err := e.Store.Tokens().Revoke(ctx, old.ID, time.Now()); err != nil {
			oauthErr(w, http.StatusInternalServerError, "server_error", "could not rotate token")
			return
		}
		scopes := old.Scopes
		if req := strings.Fields(f.Get("scope")); len(req) > 0 {
			for _, s := range req {
				if !slices.Contains(old.Scopes, s) {
					oauthErr(w, http.StatusBadRequest, "invalid_scope", "cannot widen scopes on refresh")
					return
				}
			}
			scopes = req
		}
		e.issue(w, r, old.WorkspaceID, old.AgentID, clientID, scopes)
	default:
		oauthErr(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
	}
}

func (e *Ext) issue(w http.ResponseWriter, r *http.Request, ws, agentID, clientID string, scopes []string) {
	ctx := r.Context()
	if _, err := e.Store.Agents().Get(ctx, agentID); err != nil {
		oauthErr(w, http.StatusBadRequest, "invalid_grant", "agent no longer exists")
		return
	}
	name := "oauth"
	if c, err := e.Store.OAuth().GetClient(ctx, clientID); err == nil {
		name = c.Name
	}
	now := time.Now()
	access := secrets.RandomToken("upr_at_")
	refresh := secrets.RandomToken("upr_rt_")
	at := &domain.Token{WorkspaceID: ws, AgentID: agentID, Name: name, Kind: "oauth_access", Hash: secrets.Hash(access), Scopes: scopes, ClientID: clientID, ExpiresAt: now.Add(accessTTL)}
	rt := &domain.Token{WorkspaceID: ws, AgentID: agentID, Name: name, Kind: "oauth_refresh", Hash: secrets.Hash(refresh), Scopes: scopes, ClientID: clientID, ExpiresAt: now.Add(refreshTTL)}
	if err := e.Store.Tokens().Create(ctx, at); err != nil {
		oauthErr(w, http.StatusInternalServerError, "server_error", "could not issue token")
		return
	}
	if err := e.Store.Tokens().Create(ctx, rt); err != nil {
		oauthErr(w, http.StatusInternalServerError, "server_error", "could not issue token")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	api.WriteJSON(w, http.StatusOK, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(accessTTL.Seconds()),
		"refresh_token": refresh,
		"scope":         strings.Join(scopes, " "),
	})
}
