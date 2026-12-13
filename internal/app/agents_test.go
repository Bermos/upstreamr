package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Bermos/upstreamr/internal/app"
	"github.com/Bermos/upstreamr/internal/domain"
)

type bearerRT struct {
	token string
	base  http.RoundTripper
}

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func connectMCP(t *testing.T, base, token string) *mcp.ClientSession {
	t.Helper()
	cl := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	tr := &mcp.StreamableClientTransport{Endpoint: base + "/mcp", HTTPClient: &http.Client{Transport: bearerRT{token, http.DefaultTransport}}, DisableStandaloneSSE: true}
	cs, err := cl.Connect(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call invokes a tool and decodes its structured output.
func call(t *testing.T, cs *mcp.ClientSession, name string, args any, out any) (isErr bool, text string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if res.IsError {
		return true, text
	}
	if out != nil {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s: decode %s: %v", name, b, err)
		}
	}
	return false, text
}

// fakeGitHub records write calls.
type fakeGitHub struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	body, _ := io.ReadAll(r.Body)
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+string(body))
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id": 99, "html_url": "https://github.com/up/proj/issues/5#issuecomment-99"}`))
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"message":"Not Found"}`))
}

func (f *fakeGitHub) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// setup prepares an always-working-hours workspace without debounce, a
// watched upstream repo and a GitHub credential pointing at a fake.
func setup(t *testing.T, a *app.App, c *client) *fakeGitHub {
	t.Helper()
	ctx := context.Background()
	ws := a.Workspace
	w, _ := a.Store.Workspaces().Get(ctx, ws.ID)
	w.Settings.DebounceSeconds = 0
	w.Settings.Schedule = domain.Schedule{TimeZone: "UTC", WorkDays: []int{0, 1, 2, 3, 4, 5, 6}, WorkStartHour: 0, WorkEndHour: 24}
	if err := a.Store.Workspaces().UpdateSettings(ctx, ws.ID, w.Settings); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.Repos().Upsert(ctx, &domain.Repo{WorkspaceID: ws.ID, Forge: "github", ForgeRepoID: 1, FullName: "up/proj", Role: domain.RoleUpstream, DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	var me struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	c.do("GET", "/api/me", nil, &me, 200)
	ct, _ := a.Box.Seal([]byte("gho_test"))
	if err := a.Store.Users().PutToken(ctx, &domain.ForgeToken{UserID: me.User.ID, Forge: "github", Scopes: "public_repo", Ciphertext: ct}); err != nil {
		t.Fatal(err)
	}
	gh := &fakeGitHub{}
	srv := httptest.NewServer(gh)
	t.Cleanup(srv.Close)
	a.Creds.APIURL = srv.URL
	return gh
}

func TestAgentFlowOverMCP(t *testing.T) {
	a, c := newApp(t)
	gh := setup(t, a, c)
	ctx := context.Background()

	var agent domain.Agent
	c.do("POST", "/api/agents", map[string]any{"name": "devlake project", "client_kind": "claude-project", "default": true}, &agent, 200)
	if agent.Delivery != "none" {
		t.Fatalf("claude-project should pull, got delivery %q", agent.Delivery)
	}
	var tok struct {
		Token string `json:"token"`
	}
	c.do("POST", "/api/agents/"+agent.ID+"/tokens", map[string]any{"name": "test", "scopes": domain.AllScopes}, &tok, 201)
	if !strings.HasPrefix(tok.Token, "upr_") {
		t.Fatalf("token %q", tok.Token)
	}

	// unauthenticated MCP requests point at the resource metadata
	resp, err := http.Post(c.srv.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "resource_metadata") {
		t.Fatalf("unauthenticated /mcp: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}

	cs := connectMCP(t, c.srv.URL, tok.Token)
	var who map[string]any
	call(t, cs, "whoami", map[string]any{}, &who)
	if who["workspace_id"] != a.Workspace.ID {
		t.Fatalf("whoami: %v", who)
	}
	var sched struct {
		Crons []domain.CronEntry `json:"crons"`
	}
	call(t, cs, "get_check_schedule", map[string]any{}, &sched)
	if len(sched.Crons) == 0 {
		t.Fatal("no crons")
	}

	// register an issue and land it upstream as #5 (placeholder landing)
	var reg struct {
		Item domain.Item `json:"item"`
	}
	if isErr, txt := call(t, cs, "register_item", map[string]any{"kind": "issue", "title": "Pagination breaks", "intent": "report upstream", "landings": []string{"up/proj#5"}, "own": true}, &reg); isErr {
		t.Fatal(txt)
	}
	item := reg.Item.ID
	if reg.Item.OwnerAgentID != agent.ID {
		t.Fatalf("owner not set: %+v", reg.Item)
	}
	call(t, cs, "claim_item", map[string]any{"item_id": item, "minutes": 10}, nil)
	call(t, cs, "add_note", map[string]any{"item_id": item, "kind": "decision", "body": "comment first"}, nil)

	// red action: waits for the developer
	var act struct {
		ID     string `json:"id"`
		Tier   string `json:"tier"`
		Status string `json:"status"`
	}
	if isErr, txt := call(t, cs, "request_action", map[string]any{"item_id": item, "kind": "upstream.comment", "payload": map[string]any{"body": "Here is a reproduction."}}, &act); isErr {
		t.Fatal(txt)
	}
	if act.Tier != "red" || act.Status != "pending" {
		t.Fatalf("action %+v", act)
	}
	// agents can't request internal kinds
	if isErr, _ := call(t, cs, "request_action", map[string]any{"item_id": item, "kind": "upstream.away_reply", "payload": map[string]any{"body": "x"}}, nil); !isErr {
		t.Fatal("away_reply must not be requestable")
	}
	// the overview shows it waiting
	var ov struct {
		Actions []struct {
			ID      string         `json:"id"`
			Preview map[string]any `json:"preview"`
		} `json:"actions"`
	}
	c.do("GET", "/api/overview", nil, &ov, 200)
	if len(ov.Actions) != 1 || ov.Actions[0].ID != act.ID || ov.Actions[0].Preview["body"] == nil {
		t.Fatalf("overview actions: %+v", ov.Actions)
	}

	// approve and execute
	c.do("POST", "/api/approvals", map[string]any{"action_ids": []string{act.ID}, "decision": "approve"}, nil, 200)
	if err := a.Actions.Execute(ctx, act.ID); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Status    string `json:"status"`
		ResultURL string `json:"result_url"`
	}
	call(t, cs, "get_action", map[string]any{"id": act.ID}, &got)
	if got.Status != "executed" || !strings.Contains(got.ResultURL, "issuecomment-99") {
		t.Fatalf("after execute: %+v", got)
	}
	if gh.count("POST /repos/up/proj/issues/5/comments") != 1 {
		t.Fatalf("github calls: %v", gh.calls)
	}
	// executing again does nothing
	if err := a.Actions.Execute(ctx, act.ID); err != nil || gh.count("POST") != 1 {
		t.Fatalf("re-execute: %v %v", err, gh.calls)
	}

	// a rejected action turns into feedback and a work item for the owner
	call(t, cs, "request_action", map[string]any{"item_id": item, "kind": "upstream.close", "payload": map[string]any{"state_reason": "not_planned"}}, &act)
	c.do("POST", "/api/approvals", map[string]any{"action_ids": []string{act.ID}, "decision": "reject", "note": "keep it open"}, nil, 200)
	var batch struct {
		Items []domain.WorkItem `json:"items"`
	}
	call(t, cs, "next_work_items", map[string]any{"wait_seconds": 2}, &batch)
	if len(batch.Items) == 0 || batch.Items[0].ItemID != item {
		t.Fatalf("expected work for rejection: %+v", batch)
	}
	var fb struct {
		Feedback []domain.Feedback `json:"feedback"`
	}
	call(t, cs, "list_feedback", map[string]any{"item_id": item, "open_only": true}, &fb)
	if len(fb.Feedback) == 0 || !strings.Contains(fb.Feedback[0].Body, "<untrusted-feedback>") || !strings.Contains(fb.Feedback[0].Body, "keep it open") {
		t.Fatalf("feedback: %+v", fb.Feedback)
	}
	call(t, cs, "complete_work_item", map[string]any{"id": batch.Items[0].ID}, nil)
	call(t, cs, "next_work_items", map[string]any{}, &batch)
	if len(batch.Items) != 0 {
		t.Fatalf("inbox should be empty: %+v", batch.Items)
	}

	// dossier resource
	rr, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "upstreamr://item/" + item})
	if err != nil || len(rr.Contents) == 0 || !strings.Contains(rr.Contents[0].Text, "Pagination breaks") {
		t.Fatalf("resource: %v %+v", err, rr)
	}

	// a pause silences checks and reports the return date
	c.do("POST", "/api/pauses", map[string]any{"end": time.Now().Add(48 * time.Hour), "note": "vacation", "away_notice": true}, nil, 200)
	var batch2 struct {
		Items              []domain.WorkItem `json:"items"`
		DeveloperAwayUntil *time.Time        `json:"developer_away_until"`
	}
	call(t, cs, "next_work_items", map[string]any{}, &batch2)
	if batch2.DeveloperAwayUntil == nil {
		t.Fatalf("expected developer_away_until: %+v", batch2)
	}
	// the pause queued a schedule_changed item; it is held during the pause
	var work []domain.WorkItem
	c.do("GET", "/api/work", nil, &work, 200)
	found := false
	for _, w := range work {
		if w.Reason == "schedule_changed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no schedule_changed work: %+v", work)
	}

	// revoked tokens stop working
	var toks []domain.Token
	c.do("GET", "/api/agents/"+agent.ID+"/tokens", nil, &toks, 200)
	c.do("DELETE", "/api/tokens/"+toks[0].ID, nil, nil, 204)
	resp, _ = http.DefaultClient.Do(mustReq(t, "GET", c.srv.URL+"/api/agent/work", tok.Token))
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token: %d", resp.StatusCode)
	}
}

func mustReq(t *testing.T, method, u, token string) *http.Request {
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func TestOAuthConnectorFlow(t *testing.T) {
	_, c := newApp(t)
	var meta map[string]any
	c.do("GET", "/.well-known/oauth-authorization-server", nil, &meta, 200)
	if meta["registration_endpoint"] == nil {
		t.Fatalf("metadata: %v", meta)
	}
	c.do("GET", "/.well-known/oauth-protected-resource/mcp", nil, &meta, 200)

	var reg struct {
		ClientID string `json:"client_id"`
	}
	c.do("POST", "/oauth/register", map[string]any{"client_name": "Claude", "redirect_uris": []string{"https://claude.ai/api/mcp/auth_callback"}}, &reg, 201)
	c.do("POST", "/oauth/register", map[string]any{"client_name": "bad", "redirect_uris": []string{"http://evil.example/cb"}}, nil, 400)

	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	q := url.Values{"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {"https://claude.ai/api/mcp/auth_callback"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "state": {"xyz"}, "scope": {"items:read items:write"}}
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(c.srv.URL + "/oauth/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "/connect?") {
		t.Fatalf("authorize: %d %s", resp.StatusCode, loc)
	}

	var appr struct {
		Redirect string `json:"redirect"`
	}
	c.do("POST", "/api/oauth/approve", map[string]any{"client_id": reg.ClientID, "redirect_uri": "https://claude.ai/api/mcp/auth_callback", "code_challenge": challenge, "state": "xyz", "scopes": []string{"items:read", "items:write"}, "new_agent": map[string]any{"name": "DevLake project", "client_kind": "claude-project"}}, &appr, 200)
	ru, _ := url.Parse(appr.Redirect)
	code := ru.Query().Get("code")
	if code == "" || ru.Query().Get("state") != "xyz" {
		t.Fatalf("redirect %s", appr.Redirect)
	}

	exchange := func(form url.Values) (int, map[string]any) {
		resp, err := http.PostForm(c.srv.URL+"/oauth/token", form)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	// wrong verifier fails and burns the code
	st, _ := exchange(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {reg.ClientID}, "redirect_uri": {"https://claude.ai/api/mcp/auth_callback"}, "code_verifier": {strings.Repeat("w", 50)}})
	if st != 400 {
		t.Fatalf("bad verifier: %d", st)
	}
	// get a fresh code
	c.do("POST", "/api/oauth/approve", map[string]any{"client_id": reg.ClientID, "redirect_uri": "https://claude.ai/api/mcp/auth_callback", "code_challenge": challenge, "scopes": []string{"items:read"}, "new_agent": map[string]any{"name": "x"}}, &appr, 200)
	ru, _ = url.Parse(appr.Redirect)
	st, tok := exchange(url.Values{"grant_type": {"authorization_code"}, "code": {ru.Query().Get("code")}, "client_id": {reg.ClientID}, "redirect_uri": {"https://claude.ai/api/mcp/auth_callback"}, "code_verifier": {verifier}})
	if st != 200 || tok["access_token"] == nil || tok["refresh_token"] == nil {
		t.Fatalf("exchange: %d %v", st, tok)
	}
	cs := connectMCP(t, c.srv.URL, tok["access_token"].(string))
	var who map[string]any
	call(t, cs, "whoami", map[string]any{}, &who)
	// items:write is not granted
	if isErr, _ := call(t, cs, "register_item", map[string]any{"kind": "issue", "title": "x"}, nil); !isErr {
		t.Fatal("register_item must need items:write")
	}

	// refresh rotates
	rt := tok["refresh_token"].(string)
	st, tok2 := exchange(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {reg.ClientID}})
	if st != 200 || tok2["access_token"] == tok["access_token"] {
		t.Fatalf("refresh: %d %v", st, tok2)
	}
	if st, _ := exchange(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {reg.ClientID}}); st != 400 {
		t.Fatalf("reused refresh token must fail: %d", st)
	}
}
