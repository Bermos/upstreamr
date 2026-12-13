package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"

	"github.com/Bermos/upstreamr/internal/app"
	"github.com/Bermos/upstreamr/internal/config"
)

// client is a signed-in dashboard client.
type client struct {
	t   *testing.T
	srv *httptest.Server
	hc  *http.Client
}

func newApp(t *testing.T) (*app.App, *client) {
	t.Helper()
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = t.TempDir()
	cfg.Database = "sqlite:" + cfg.DataDir + "/db.sqlite"
	cfg.Dev = true
	cfg.Sync.Disabled = true
	cfg.Workspace = "test"
	a, err := app.New(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	cfg.PublicURL = srv.URL
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, srv: srv, hc: &http.Client{Jar: jar}}
	c.do("POST", "/auth/dev-login", nil, nil, http.StatusNoContent)
	return a, c
}

func (c *client) do(method, path string, in, out any, want int) {
	c.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.srv.URL+path, body)
	req.Header.Set("X-Requested-With", "upstreamr")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, resp.StatusCode, want, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			c.t.Fatalf("%s %s: decode: %v: %s", method, path, err, raw)
		}
	}
}

func TestDashboardAPI(t *testing.T) {
	_, c := newApp(t)
	var me map[string]any
	c.do("GET", "/api/me", nil, &me, 200)
	if me["role"] != "owner" {
		t.Fatalf("first user must be owner: %v", me)
	}
	var ov map[string]any
	c.do("GET", "/api/overview", nil, &ov, 200)

	// create an issue item by hand and annotate it
	var created struct {
		Item struct{ ID string } `json:"item"`
	}
	c.do("POST", "/api/items", map[string]any{"kind": "issue", "title": "GitLab pagination breaks after 100 MRs", "intent": "Report upstream"}, &created, 200)
	c.do("POST", "/api/items/"+created.Item.ID+"/notes", map[string]any{"kind": "decision", "body": "File it upstream first"}, nil, 200)
	var dossier struct {
		Item  struct{ Intent string }
		Notes []any
	}
	c.do("GET", "/api/items/"+created.Item.ID, nil, &dossier, 200)
	if dossier.Item.Intent != "Report upstream" || len(dossier.Notes) != 2 {
		t.Fatalf("dossier: %+v", dossier)
	}
	var items []map[string]any
	c.do("GET", "/api/items?kind=issue", nil, &items, 200)
	if len(items) != 1 {
		t.Fatalf("items: %v", items)
	}

	// settings round trip with cron rendering
	var st struct {
		Settings map[string]any `json:"settings"`
		Crons    []struct{ Cron string }
	}
	c.do("GET", "/api/settings", nil, &st, 200)
	if len(st.Crons) != 3 || st.Crons[0].Cron != "*/15 8-17 * * 1-5" {
		t.Fatalf("crons: %+v", st.Crons)
	}

	// CSRF header is required for writes
	req, _ := http.NewRequest("POST", c.srv.URL+"/api/sync", nil)
	resp, _ := c.hc.Do(req)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("want 403 without X-Requested-With, got %d", resp.StatusCode)
	}
	// unauthenticated requests are refused
	resp, _ = http.Get(c.srv.URL + "/api/me")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", resp.StatusCode)
	}
}

func TestWebhookSignature(t *testing.T) {
	_, c := newApp(t)
	resp, _ := http.Post(c.srv.URL+"/hooks/github", "application/json", bytes.NewReader([]byte("{}")))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("webhooks without a secret must be off, got %d", resp.StatusCode)
	}
}
