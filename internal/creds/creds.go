// Package creds hands out the developer's GitHub credential. Only the
// poller, the git cache and the executor use it; API and MCP handlers never
// see the token.
package creds

import (
	"context"
	"errors"
	"sync"

	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/forge/github"
	"github.com/Bermos/upstreamr/internal/secrets"
	"github.com/Bermos/upstreamr/internal/store"
)

// ErrNoToken means nobody connected GitHub yet.
var ErrNoToken = errors.New("no GitHub account connected: sign in on the dashboard first")

// Provider resolves the workspace owner's token.
type Provider struct {
	Store  store.Store
	Box    *secrets.Box
	APIURL string

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	token string
	login string
	at    string
}

// Identity is a resolved credential.
type Identity struct {
	Token  string
	Login  string
	UserID string
}

// For returns the credential of the first owner (or member) of the workspace
// that has a GitHub token.
func (p *Provider) For(ctx context.Context, workspaceID string) (*Identity, error) {
	members, err := p.Store.Workspaces().Members(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	// owners first
	ordered := make([]domain.Member, 0, len(members))
	for _, m := range members {
		if m.Role == "owner" {
			ordered = append(ordered, m)
		}
	}
	for _, m := range members {
		if m.Role != "owner" {
			ordered = append(ordered, m)
		}
	}
	for _, m := range ordered {
		t, err := p.Store.Users().GetToken(ctx, m.UserID, "github")
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		key := m.UserID + t.UpdatedAt.String()
		p.mu.Lock()
		if p.cache == nil {
			p.cache = map[string]cached{}
		}
		c, ok := p.cache[m.UserID]
		p.mu.Unlock()
		if ok && c.at == key {
			return &Identity{Token: c.token, Login: c.login, UserID: m.UserID}, nil
		}
		pt, err := p.Box.Open(t.Ciphertext)
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		p.cache[m.UserID] = cached{token: string(pt), login: m.Login, at: key}
		p.mu.Unlock()
		return &Identity{Token: string(pt), Login: m.Login, UserID: m.UserID}, nil
	}
	return nil, ErrNoToken
}

// Client returns a GitHub client for the workspace credential.
func (p *Provider) Client(ctx context.Context, workspaceID string) (*github.Client, *Identity, error) {
	id, err := p.For(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	return github.New(p.APIURL, id.Token), id, nil
}
