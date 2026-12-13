package inbox_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/inbox"
	"github.com/Bermos/upstreamr/internal/secrets"
	"github.com/Bermos/upstreamr/internal/store/sqlite"
)

type env struct {
	in  *inbox.Inbox
	db  *sqlite.DB
	ws  *domain.Workspace
	box *secrets.Box
	now time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ws := &domain.Workspace{Name: "w", Settings: domain.WorkspaceSettings{Schedule: domain.DefaultSchedule(), DebounceSeconds: 600}}
	if err := db.Workspaces().Create(ctx, ws); err != nil {
		t.Fatal(err)
	}
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{db: db, ws: ws, box: box}
	e.in = inbox.New(db, bus.New(), box, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	// Wednesday 10:00 UTC: working hours by default
	e.now = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	e.in.Now = func() time.Time { return e.now }
	return e
}

func (e *env) agent(t *testing.T, a *domain.Agent) *domain.Agent {
	t.Helper()
	a.WorkspaceID = e.ws.ID
	if err := e.db.Agents().Create(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestDebounceScheduleAndPause(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.agent(t, &domain.Agent{Name: "project", ClientKind: domain.ClientClaudeProject, Delivery: "none"})

	e.in.Signal(ctx, e.ws.ID, "item1", "upstream feedback", []string{"f1"}, false)
	e.in.Signal(ctx, e.ws.ID, "item1", "upstream feedback", []string{"f2"}, false)
	b, err := e.in.Next(ctx, a, 0, 0)
	if err != nil || len(b.Items) != 0 {
		t.Fatalf("debounced work must wait: %+v %v", b, err)
	}
	e.now = e.now.Add(11 * time.Minute)
	b, _ = e.in.Next(ctx, a, 0, 0)
	if len(b.Items) != 1 || len(b.Items[0].Details) != 2 {
		t.Fatalf("expected one coalesced item: %+v", b.Items)
	}
	// claimed items are not returned again
	if b2, _ := e.in.Next(ctx, a, 0, 0); len(b2.Items) != 0 {
		t.Fatalf("claimed item returned again")
	}

	// off hours: only urgent work
	e.now = time.Date(2026, 12, 16, 22, 0, 0, 0, time.UTC)
	e.in.Signal(ctx, e.ws.ID, "item2", "review", nil, false)
	e.in.Signal(ctx, e.ws.ID, "item3", "conflict", nil, true)
	e.now = e.now.Add(11 * time.Minute)
	b, _ = e.in.Next(ctx, a, 0, 0)
	if len(b.Items) != 1 || b.Items[0].ItemID != "item3" || b.Note == "" {
		t.Fatalf("off hours: %+v", b)
	}

	// pause: nothing, then a daily digest
	p := &domain.Pause{WorkspaceID: e.ws.ID, Start: e.now.Add(-time.Hour), End: e.now.Add(72 * time.Hour)}
	if err := e.db.Pauses().Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	e.now = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	b, _ = e.in.Next(ctx, a, 0, 0)
	if len(b.Items) != 0 || b.DeveloperAwayUntil == nil {
		t.Fatalf("pause: %+v", b)
	}
	p.DailyDigest = true
	_ = e.db.Pauses().Update(ctx, p)
	b, _ = e.in.Next(ctx, a, 0, 0)
	if len(b.Items) != 1 {
		t.Fatalf("digest: %+v", b)
	}
	e.in.Signal(ctx, e.ws.ID, "item4", "review", nil, true)
	if b, _ = e.in.Next(ctx, a, 0, 0); len(b.Items) != 0 {
		t.Fatalf("only one digest a day: %+v", b)
	}
	e.now = e.now.Add(24 * time.Hour)
	if b, _ = e.in.Next(ctx, a, 0, 0); len(b.Items) != 1 {
		t.Fatalf("next day's digest: %+v", b)
	}
}

func TestScheduleOutput(t *testing.T) {
	e := newEnv(t)
	a := e.agent(t, &domain.Agent{Name: "project", ClientKind: domain.ClientClaudeProject})
	cs := e.in.Schedule(context.Background(), a)
	want := []string{"*/15 8-17 * * 1-5", "0 0-7,18-23 * * 1-5", "0 * * * 0,6"}
	if len(cs.Crons) != 3 {
		t.Fatalf("crons %+v", cs.Crons)
	}
	for i, c := range cs.Crons {
		if c.Cron != want[i] {
			t.Errorf("cron %d = %q, want %q", i, c.Cron, want[i])
		}
	}
	if !cs.InWorkingNow {
		t.Error("Wednesday 10:00 should be working hours")
	}
}

func TestRoutineFire(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	var mu sync.Mutex
	var bodies []string
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, r.URL.Path+" "+string(b))
		auth = append(auth, r.Header.Get("Authorization")+"|"+r.Header.Get("anthropic-version"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"type":"routine_fire","claude_code_session_id":"s1","claude_code_session_url":"https://claude.ai/code/session_1"}`))
	}))
	defer srv.Close()
	e.in.RoutineURL = srv.URL
	ct, _ := e.box.Seal([]byte("sk-ant-oat01-test"))
	a := e.agent(t, &domain.Agent{Name: "cc", ClientKind: domain.ClientClaudeCodeCloud, Delivery: "routine", RoutineID: "trig_123", RoutineTokenCipher: ct})

	e.in.Signal(ctx, e.ws.ID, "item1", "review", []string{"secret review text id"}, true)
	e.in.Signal(ctx, e.ws.ID, "item2", "ci", nil, true)
	e.in.Run(cancelSoon(ctx))
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("expected one coalesced fire, got %v", bodies)
	}
	if !strings.HasPrefix(bodies[0], "/trig_123/fire ") || strings.Contains(bodies[0], "secret review") {
		t.Fatalf("fire body must carry only ids: %s", bodies[0])
	}
	var payload map[string]string
	_ = json.Unmarshal([]byte(strings.TrimPrefix(bodies[0], "/trig_123/fire ")), &payload)
	if !strings.Contains(payload["text"], "upstreamr work items:") {
		t.Fatalf("text %q", payload["text"])
	}
	if auth[0] != "Bearer sk-ant-oat01-test|2026-10-21" {
		t.Fatalf("headers %q", auth[0])
	}
	ws, _ := e.db.Work().List(ctx, e.ws.ID, []domain.WorkStatus{domain.WorkQueued}, 10)
	for _, w := range ws {
		if w.AgentID == a.ID && (w.DeliveredVia != "routine" || w.SessionURL != "https://claude.ai/code/session_1") {
			t.Fatalf("not marked delivered: %+v", w)
		}
	}
}

func cancelSoon(ctx context.Context) context.Context {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	_ = cancel
	return ctx
}
