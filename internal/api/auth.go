package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/forge/github"
	"github.com/Bermos/upstreamr/internal/secrets"
	"github.com/Bermos/upstreamr/internal/store"
)

const (
	sessionCookie = "upstreamr_session"
	stateCookie   = "upstreamr_oauth_state"
	sessionTTL    = 30 * 24 * time.Hour
)

func (s *Server) oauth() github.OAuth {
	return github.OAuth{
		ClientID: s.Cfg.GitHub.ClientID, ClientSecret: s.Cfg.GitHub.ClientSecret, WebURL: s.Cfg.GitHub.WebURL,
		RedirectURL: s.Cfg.PublicURL + "/auth/github/callback", Scopes: s.Cfg.GitHub.Scopes,
	}
}

func (s *Server) secureCookies() bool {
	return strings.HasPrefix(s.Cfg.PublicURL, "https://") && !s.Cfg.Dev
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.Cfg.GitHubConfigured() {
		writeErr(w, http.StatusPreconditionFailed, "GitHub OAuth is not configured (set github.client_id and UPSTREAMR_GITHUB_CLIENT_SECRET)")
		return
	}
	state := secrets.RandomToken("")
	next := r.URL.Query().Get("next")
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		next = "/"
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: state + "|" + next, Path: "/auth/github", HttpOnly: true, Secure: s.secureCookies(), SameSite: http.SameSiteLaxMode, MaxAge: 600})
	http.Redirect(w, r, s.oauth().AuthorizeURL(state), http.StatusFound)
}

func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, err := r.Cookie(stateCookie)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "missing OAuth state; start again")
		return
	}
	state, next, _ := strings.Cut(c.Value, "|")
	if r.URL.Query().Get("state") == "" || !hmac.Equal([]byte(state), []byte(r.URL.Query().Get("state"))) {
		writeErr(w, http.StatusBadRequest, "OAuth state mismatch")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Path: "/auth/github", MaxAge: -1})
	token, scopes, err := s.oauth().Exchange(ctx, r.URL.Query().Get("code"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	gh := github.New(s.Cfg.GitHub.APIURL, token)
	gu, hdrScopes, err := gh.CurrentUser(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if hdrScopes != "" {
		scopes = hdrScopes
	}
	u, err := s.signIn(r, gu.ID, gu.Login, gu.Name, gu.AvatarURL)
	if err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	ct, err := s.Box.Seal([]byte(token))
	if err != nil {
		WriteErr(w, err)
		return
	}
	if err := s.Store.Users().PutToken(ctx, &domain.ForgeToken{UserID: u.ID, Forge: "github", Scopes: scopes, Ciphertext: ct}); err != nil {
		WriteErr(w, err)
		return
	}
	if err := s.startSession(w, r, u.ID); err != nil {
		WriteErr(w, err)
		return
	}
	// first sign-in: kick off a full sync
	if ms, err := s.Store.Workspaces().MemberOf(ctx, u.ID); err == nil && len(ms) > 0 && s.Tracker != nil {
		_ = s.Tracker.MarkAllDirty(ctx, ms[0].WorkspaceID)
	}
	http.Redirect(w, r, next, http.StatusFound)
}

// signIn checks the allowlist, upserts the user and makes them a member.
func (s *Server) signIn(r *http.Request, forgeID int64, login, name, avatar string) (*domain.User, error) {
	ctx := r.Context()
	ws, err := s.Store.Workspaces().GetByName(ctx, s.Cfg.Workspace)
	if err != nil {
		return nil, err
	}
	members, err := s.Store.Workspaces().Members(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	allowed := false
	for _, a := range s.Cfg.GitHub.AllowedLogins {
		if strings.EqualFold(strings.TrimSpace(a), login) {
			allowed = true
		}
	}
	isMember := false
	for _, m := range members {
		if strings.EqualFold(m.Login, login) {
			isMember = true
		}
	}
	if len(s.Cfg.GitHub.AllowedLogins) == 0 && len(members) == 0 {
		allowed = true // first user claims an unconfigured instance
	}
	if !allowed && !isMember {
		return nil, errors.New("this GitHub account is not allowed on this upstreamr instance (github.allowed_logins)")
	}
	u := &domain.User{Forge: "github", ForgeID: forgeID, Login: login, Name: name, AvatarURL: avatar}
	if err := s.Store.Users().Upsert(ctx, u); err != nil {
		return nil, err
	}
	if !isMember {
		role := "member"
		if len(members) == 0 {
			role = "owner"
		}
		if err := s.Store.Workspaces().AddMember(ctx, &domain.Member{WorkspaceID: ws.ID, UserID: u.ID, Role: role}); err != nil {
			return nil, err
		}
	}
	return u, nil
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, userID string) error {
	raw := secrets.RandomToken("")
	device := r.UserAgent()
	if len(device) > 200 {
		device = device[:200]
	}
	if err := s.Store.Users().CreateSession(r.Context(), &domain.WebSession{ID: secrets.Hash(raw), UserID: userID, Device: device, ExpiresAt: time.Now().Add(sessionTTL)}); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: raw, Path: "/", HttpOnly: true, Secure: s.secureCookies(), SameSite: http.SameSiteLaxMode, MaxAge: int(sessionTTL.Seconds())})
	return nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = s.Store.Users().DeleteSession(r.Context(), secrets.Hash(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1})
	w.WriteHeader(http.StatusNoContent)
}

// handleDevLogin signs in a local developer without GitHub. It only works in
// dev mode on an instance without GitHub OAuth, for trying the dashboard.
func (s *Server) handleDevLogin(w http.ResponseWriter, r *http.Request) {
	if !s.Cfg.Dev || s.Cfg.GitHubConfigured() {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	u, err := s.signIn(r, -1, "dev", "Local developer", "")
	if err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	if err := s.startSession(w, r, u.ID); err != nil {
		WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleGitHubWebhook accepts fork webhooks from a GitHub App or repo hooks.
func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	secret := s.Cfg.GitHub.WebhookSecret
	if secret == "" {
		writeErr(w, http.StatusNotFound, "webhooks are not configured")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 25<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "body too large")
		return
	}
	if !VerifySignature(secret, r.Header.Get("X-Hub-Signature-256"), body) {
		writeErr(w, http.StatusUnauthorized, "bad signature")
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	if event == "ping" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := s.Tracker.RecordWebhook(r.Context(), r.Header.Get("X-GitHub-Delivery"), event, body); err != nil && !errors.Is(err, store.ErrNotFound) {
		WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// VerifySignature checks an X-Hub-Signature-256 header.
func VerifySignature(secret, header string, body []byte) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return false
	}
	want, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}
