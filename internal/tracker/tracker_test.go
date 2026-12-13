package tracker_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/config"
	"github.com/Bermos/upstreamr/internal/creds"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/gitcache"
	"github.com/Bermos/upstreamr/internal/secrets"
	"github.com/Bermos/upstreamr/internal/store"
	"github.com/Bermos/upstreamr/internal/store/sqlite"
	"github.com/Bermos/upstreamr/internal/tracker"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, file, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeGitHub serves the subset of the REST API the tracker uses.
type fakeGitHub struct {
	mu       sync.Mutex
	repos    map[string]map[string]any // full name -> repo json
	issues   map[string][]map[string]any
	pulls    map[string]map[int]map[string]any
	reviews  map[string]map[int][]map[string]any
	comments map[string]map[int][]map[string]any
	checks   map[string]string // sha -> conclusion
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	out := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case p == "/user":
		w.Header().Set("X-OAuth-Scopes", "public_repo, read:user")
		out(map[string]any{"id": 1, "login": "dev"})
	case p == "/notifications":
		out([]any{})
	case parts[0] == "repositories":
		for _, rp := range f.repos {
			if fmt.Sprint(rp["id"]) == parts[1] {
				out(rp)
				return
			}
		}
		http.NotFound(w, r)
	case parts[0] == "repos" && len(parts) == 3:
		name := parts[1] + "/" + parts[2]
		if rp, ok := f.repos[name]; ok {
			out(rp)
			return
		}
		http.NotFound(w, r)
	case parts[0] == "repos" && parts[3] == "issues" && len(parts) == 4:
		name := parts[1] + "/" + parts[2]
		creator := r.URL.Query().Get("creator")
		var res []map[string]any
		for _, is := range f.issues[name] {
			if creator == "" || is["user"].(map[string]any)["login"] == creator {
				res = append(res, is)
			}
		}
		if res == nil {
			res = []map[string]any{}
		}
		out(res)
	case parts[0] == "repos" && parts[3] == "issues" && len(parts) == 6 && parts[5] == "comments":
		name := parts[1] + "/" + parts[2]
		var n int
		fmt.Sscan(parts[4], &n)
		c := f.comments[name][n]
		if c == nil {
			c = []map[string]any{}
		}
		out(c)
	case parts[0] == "repos" && parts[3] == "pulls" && len(parts) == 5:
		name := parts[1] + "/" + parts[2]
		var n int
		fmt.Sscan(parts[4], &n)
		out(f.pulls[name][n])
	case parts[0] == "repos" && parts[3] == "pulls" && parts[5] == "reviews":
		name := parts[1] + "/" + parts[2]
		var n int
		fmt.Sscan(parts[4], &n)
		rv := f.reviews[name][n]
		if rv == nil {
			rv = []map[string]any{}
		}
		out(rv)
	case parts[0] == "repos" && parts[3] == "pulls" && parts[5] == "comments":
		out([]any{})
	case parts[0] == "repos" && parts[3] == "commits" && parts[5] == "check-runs":
		concl := f.checks[parts[4]]
		if concl == "" {
			out(map[string]any{"check_runs": []any{}})
			return
		}
		out(map[string]any{"check_runs": []any{map[string]any{"id": 1, "name": "build", "status": "completed", "conclusion": concl}}})
	case parts[0] == "repos" && parts[3] == "commits" && parts[5] == "status":
		out(map[string]any{"state": "pending", "total_count": 0})
	default:
		w.WriteHeader(404)
		io.WriteString(w, `{"message":"not found: `+p+`"}`)
	}
}

type recSignals struct {
	mu   sync.Mutex
	sigs []string
}

func (r *recSignals) Signal(_ context.Context, _, itemID, reason string, _ []string, _ bool) {
	r.mu.Lock()
	r.sigs = append(r.sigs, itemID+":"+reason)
	r.mu.Unlock()
}

func TestSyncEndToEnd(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()

	// upstream repo with main
	up := filepath.Join(root, "upstream")
	os.MkdirAll(up, 0o755)
	run(t, up, "init", "-q", "-b", "main")
	write(t, up, "a.go", "package a\n")
	run(t, up, "add", ".")
	run(t, up, "commit", "-q", "-m", "init")

	// fork: clone, feature branch, integration branch containing the feature
	fork := filepath.Join(root, "fork")
	run(t, root, "clone", "-q", up, fork)
	run(t, fork, "checkout", "-q", "-b", "fix-pagination")
	write(t, fork, "b.go", "package a\n\nfunc B() {}\n")
	run(t, fork, "add", ".")
	run(t, fork, "commit", "-q", "-m", "fix(gitlab): pagination")
	head := run(t, fork, "rev-parse", "HEAD")
	run(t, fork, "update-ref", "refs/pull/1/head", head)
	run(t, fork, "checkout", "-q", "-b", "integration", "main")
	run(t, fork, "merge", "-q", "--no-ff", "-m", "merge fix", "fix-pagination")
	// upstream PR from the fork branch
	run(t, up, "fetch", "-q", fork, "fix-pagination:refs/pull/7/head")

	now := time.Now().UTC().Format(time.RFC3339)
	user := map[string]any{"login": "dev", "id": 1, "type": "User"}
	maint := map[string]any{"login": "maintainer", "id": 2, "type": "User"}
	fake := &fakeGitHub{
		repos: map[string]map[string]any{
			"apache/devlake": {"id": 100, "full_name": "apache/devlake", "default_branch": "main", "clone_url": up, "html_url": "https://github.com/apache/devlake"},
			"dev/devlake":    {"id": 200, "full_name": "dev/devlake", "default_branch": "main", "clone_url": fork, "html_url": "https://github.com/dev/devlake", "fork": true, "parent": map[string]any{"id": 100, "full_name": "apache/devlake"}},
		},
		issues: map[string][]map[string]any{
			"dev/devlake":    {{"id": 1, "number": 1, "state": "closed", "title": "fix(gitlab): pagination", "user": user, "pull_request": map[string]any{"url": "x"}, "created_at": now, "updated_at": now}},
			"apache/devlake": {{"id": 2, "number": 7, "state": "open", "title": "fix(gitlab): pagination", "user": user, "pull_request": map[string]any{"url": "x"}, "created_at": now, "updated_at": now}, {"id": 3, "number": 8, "state": "open", "title": "Pagination is broken", "body": "", "user": user, "created_at": now, "updated_at": now}},
		},
		pulls: map[string]map[int]map[string]any{
			"dev/devlake": {1: {"id": 11, "number": 1, "state": "closed", "merged": true, "merged_at": now, "title": "fix(gitlab): pagination", "user": user, "html_url": "https://github.com/dev/devlake/pull/1",
				"head": map[string]any{"ref": "fix-pagination", "sha": head, "repo": map[string]any{"full_name": "dev/devlake"}}, "base": map[string]any{"ref": "main", "sha": ""}, "created_at": now, "updated_at": now}},
			"apache/devlake": {7: {"id": 12, "number": 7, "state": "open", "title": "fix(gitlab): pagination", "body": "Fixes #8", "user": user, "html_url": "https://github.com/apache/devlake/pull/7",
				"head": map[string]any{"ref": "fix-pagination", "sha": head, "repo": map[string]any{"full_name": "dev/devlake"}}, "base": map[string]any{"ref": "main", "sha": ""}, "created_at": now, "updated_at": now}},
		},
		reviews: map[string]map[int][]map[string]any{
			"apache/devlake": {7: {{"id": 900, "user": maint, "state": "CHANGES_REQUESTED", "body": "Please add a test", "html_url": "https://github.com/apache/devlake/pull/7#r900", "submitted_at": now}}},
		},
		comments: map[string]map[int][]map[string]any{},
		checks:   map[string]string{head: "failure"},
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	db, err := sqlite.Open(ctx, filepath.Join(root, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	box, _, _ := secrets.LoadOrCreate("", root)
	w := &domain.Workspace{Name: "devlake", Settings: domain.WorkspaceSettings{Schedule: domain.DefaultSchedule()}}
	must(t, db.Workspaces().Create(ctx, w))
	u := &domain.User{Forge: "github", ForgeID: 1, Login: "dev"}
	must(t, db.Users().Upsert(ctx, u))
	must(t, db.Workspaces().AddMember(ctx, &domain.Member{WorkspaceID: w.ID, UserID: u.ID, Role: "owner"}))
	ct, _ := box.Seal([]byte("tok"))
	must(t, db.Users().PutToken(ctx, &domain.ForgeToken{UserID: u.ID, Forge: "github", Ciphertext: ct}))

	cfg := &config.Config{Workspace: "devlake", Repos: []config.RepoConfig{{Name: "apache/devlake", Role: "upstream"}, {Name: "dev/devlake", Role: "fork", Upstream: "apache/devlake"}},
		Integration: []config.IntegrationConfig{{Repo: "dev/devlake", Branch: "integration", Base: "upstream/main", Environment: "prod"}},
		Sync:        config.Sync{RepoInterval: time.Hour, NotificationsInterval: time.Minute, GitInterval: time.Minute}}
	cp := &creds.Provider{Store: db, Box: box, APIURL: srv.URL}
	sig := &recSignals{}
	tr := tracker.New(db, cfg, cp, gitcache.New(filepath.Join(root, "git"), nil), bus.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	tr.Signals = sig

	if err := tr.SyncWorkspace(ctx, w.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	changes, err := db.Items().List(ctx, store.ItemFilter{WorkspaceID: w.ID, Kind: domain.KindChange})
	must(t, err)
	if len(changes) != 1 {
		t.Fatalf("want 1 change (fork and upstream PR linked by head branch), got %d", len(changes))
	}
	ch := changes[0]
	ls, _ := db.Landings().ListByItem(ctx, ch.ID)
	if len(ls) != 2 {
		t.Fatalf("want 2 landings, got %d", len(ls))
	}
	if ch.Category != "gitlab" {
		t.Errorf("category: %q", ch.Category)
	}
	if ch.CurrentRevisionID == "" {
		t.Fatal("revision not computed")
	}
	for _, cond := range []string{domain.CondIntegrated, domain.CondUpstreamOpen, domain.CondCIFailing, domain.CondNeedsAgent} {
		if !ch.Conditions.True(cond) {
			t.Errorf("want %s true, conditions: %+v", cond, ch.Conditions)
		}
	}
	if ch.Conditions.True(domain.CondDrifted) {
		t.Errorf("not drifted: %+v", ch.Conditions[domain.CondDrifted])
	}
	if ch.Stage != domain.StageUpstream {
		t.Errorf("stage %s", ch.Stage)
	}
	fbs, _ := db.Feedback().ListByItem(ctx, ch.ID, true)
	if len(fbs) != 2 { // review + CI failure
		t.Errorf("want 2 feedback items, got %d: %+v", len(fbs), fbs)
	}
	if len(sig.sigs) == 0 {
		t.Error("expected a signal for upstream feedback")
	}
	issues, _ := db.Items().List(ctx, store.ItemFilter{WorkspaceID: w.ID, Kind: domain.KindIssue})
	if len(issues) != 1 || !issues[0].Conditions.True(domain.CondLinked) {
		t.Fatalf("issue should be linked via 'Fixes #8': %+v", issues)
	}

	// a second sync is idempotent
	if err := tr.SyncWorkspace(ctx, w.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	changes, _ = db.Items().List(ctx, store.ItemFilter{WorkspaceID: w.ID, Kind: domain.KindChange})
	revs, _ := db.Revisions().ListByChange(ctx, changes[0].ID)
	if len(changes) != 1 || len(revs) != 1 {
		t.Fatalf("idempotency: %d changes, %d revisions", len(changes), len(revs))
	}

	// fork branch gets a new commit that is not in integration -> drifted (outdated)
	run(t, fork, "checkout", "-q", "fix-pagination")
	write(t, fork, "b.go", "package a\n\nfunc B() { _ = 1 }\n")
	run(t, fork, "commit", "-q", "-am", "address review")
	head2 := run(t, fork, "rev-parse", "HEAD")
	run(t, fork, "update-ref", "refs/pull/1/head", head2)
	fake.mu.Lock()
	later := time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	fake.pulls["dev/devlake"][1]["head"] = map[string]any{"ref": "fix-pagination", "sha": head2, "repo": map[string]any{"full_name": "dev/devlake"}}
	fake.pulls["dev/devlake"][1]["updated_at"] = later
	fake.issues["dev/devlake"][0]["updated_at"] = later
	fake.mu.Unlock()
	if err := tr.SyncWorkspace(ctx, w.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	got, _ := db.Items().Get(ctx, ch.ID)
	if got.Conditions.True(domain.CondIntegrated) || !got.Conditions.True(domain.CondDrifted) {
		t.Fatalf("want drifted after new commit: %+v", got.Conditions)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
