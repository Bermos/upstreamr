package reconcile_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/config"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/gitcache"
	"github.com/Bermos/upstreamr/internal/reconcile"
	"github.com/Bermos/upstreamr/internal/store/sqlite"
	"github.com/Bermos/upstreamr/internal/tracker"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=dev", "GIT_AUTHOR_EMAIL=dev@example.com", "GIT_COMMITTER_NAME=dev", "GIT_COMMITTER_EMAIL=dev@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

type sig struct{ calls []string }

func (s *sig) Signal(_ context.Context, _, itemID, reason string, _ []string, urgent bool) {
	s.calls = append(s.calls, itemID+":"+reason)
}

func TestBuildMergeSkipsConflictsAndMerged(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	_ = os.MkdirAll(src, 0o755)
	git(t, src, "init", "-q", "-b", "main")
	write(t, src, "a.txt", "one\ntwo\nthree\n")
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "base")
	// change A edits line one, change B edits line one differently (conflict), change C adds a file
	git(t, src, "checkout", "-q", "-b", "a")
	write(t, src, "a.txt", "ONE\ntwo\nthree\n")
	git(t, src, "commit", "-q", "-am", "A")
	headA := git(t, src, "rev-parse", "HEAD")
	git(t, src, "checkout", "-q", "main")
	git(t, src, "checkout", "-q", "-b", "b")
	write(t, src, "a.txt", "uno\ntwo\nthree\n")
	git(t, src, "commit", "-q", "-am", "B")
	headB := git(t, src, "rev-parse", "HEAD")
	git(t, src, "checkout", "-q", "main")
	git(t, src, "checkout", "-q", "-b", "c")
	write(t, src, "c.txt", "c\n")
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "C")
	headC := git(t, src, "rev-parse", "HEAD")
	git(t, src, "checkout", "-q", "main")

	db, err := sqlite.Open(ctx, filepath.Join(tmp, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ws := &domain.Workspace{Name: "w", Settings: domain.WorkspaceSettings{Schedule: domain.DefaultSchedule()}}
	_ = db.Workspaces().Create(ctx, ws)
	up := &domain.Repo{WorkspaceID: ws.ID, Forge: "github", ForgeRepoID: 1, FullName: "up/proj", Role: domain.RoleUpstream, CloneURL: src}
	_ = db.Repos().Upsert(ctx, up)
	fork := &domain.Repo{WorkspaceID: ws.ID, Forge: "github", ForgeRepoID: 2, FullName: "me/proj", Role: domain.RoleFork, UpstreamRepoID: up.ID, CloneURL: src}
	_ = db.Repos().Upsert(ctx, fork)

	cache := gitcache.New(filepath.Join(tmp, "git"), nil)
	tr := tracker.New(db, &config.Config{}, nil, cache, bus.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	g, err := tr.Network(ctx, fork)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.FetchBranches(ctx, gitcache.RemoteName(up.ID), src); err != nil {
		t.Fatal(err)
	}
	if err := g.FetchBranches(ctx, gitcache.RemoteName(fork.ID), src); err != nil {
		t.Fatal(err)
	}

	mk := func(title, head string) string {
		it := &domain.Item{WorkspaceID: ws.ID, Kind: domain.KindChange, Title: title, Conditions: domain.Conditions{}}
		if err := db.Items().Create(ctx, it); err != nil {
			t.Fatal(err)
		}
		rev := &domain.Revision{WorkspaceID: ws.ID, ChangeID: it.ID, Seq: 1, HeadSHA: head}
		if err := db.Revisions().Create(ctx, rev); err != nil {
			t.Fatal(err)
		}
		it.CurrentRevisionID = rev.ID
		_ = db.Items().Update(ctx, it)
		return it.ID
	}
	a, b, c := mk("A", headA), mk("B", headB), mk("C", headC)
	tg := &domain.IntegrationTarget{WorkspaceID: ws.ID, RepoID: fork.ID, Branch: "integration", BaseRef: "upstream/main", BuildMode: domain.BuildMerge, Reconcile: true}
	if err := db.Targets().Upsert(ctx, tg); err != nil {
		t.Fatal(err)
	}
	if err := db.Targets().SetDesired(ctx, tg.ID, []string{a, b, c}, tg.DesiredVersion); err != nil {
		t.Fatal(err)
	}

	s := &sig{}
	r := reconcile.New(db, tr, nil, nil, bus.New(), s, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.Push = false
	build, err := r.Build(ctx, tg.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if build.Status != reconcile.StatusCandidate || len(build.Included) != 2 || len(build.Skipped) != 1 || build.Skipped[0].ChangeID != b {
		t.Fatalf("build: %+v\n%s", build, build.Log)
	}
	if !strings.Contains(build.Skipped[0].Reason, "a.txt") {
		t.Fatalf("conflict reason: %q", build.Skipped[0].Reason)
	}
	// merge mode keeps the fork commits as parents
	for _, h := range []string{headA, headC} {
		if !g.IsAncestor(ctx, h, build.ResultSHA) {
			t.Fatalf("%s not in build result", h)
		}
	}
	itB, _ := db.Items().Get(ctx, b)
	if !itB.Conditions.True(domain.CondConflicted) {
		t.Fatalf("B should be Conflicted: %+v", itB.Conditions)
	}
	if len(s.calls) != 1 || !strings.HasPrefix(s.calls[0], b+":") {
		t.Fatalf("signals: %v", s.calls)
	}
	// same inputs: no new build
	again, _ := r.Build(ctx, tg.ID, false)
	if again.ID != build.ID {
		t.Fatal("unchanged inputs must reuse the build")
	}

	// upstream merges C: it drops out of the carry stack; B stops conflicting
	// once A is excluded
	git(t, src, "merge", "-q", "--no-ff", "-m", "merge C", "c")
	if err := g.FetchBranches(ctx, gitcache.RemoteName(up.ID), src); err != nil {
		t.Fatal(err)
	}
	cur, _ := db.Targets().Get(ctx, tg.ID)
	_ = db.Targets().SetDesired(ctx, tg.ID, []string{b, c}, cur.DesiredVersion)
	build2, err := r.Build(ctx, tg.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(build2.Included) != 1 || build2.Included[0].ChangeID != b || len(build2.Skipped) != 1 || build2.Skipped[0].Reason != "merged upstream" {
		t.Fatalf("build2: %+v\n%s", build2, build2.Log)
	}
	itB, _ = db.Items().Get(ctx, b)
	if itB.Conditions.True(domain.CondConflicted) {
		t.Fatal("B should no longer be Conflicted")
	}
	old, _ := db.Builds().Get(ctx, build.ID)
	if old.Status != reconcile.StatusSuperseded {
		t.Fatalf("old build status %s", old.Status)
	}

	// replay mode gives a linear history with the same content
	cur, _ = db.Targets().Get(ctx, tg.ID)
	cur.BuildMode = domain.BuildReplay
	_ = db.Targets().Upsert(ctx, cur)
	build3, err := r.Build(ctx, tg.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if g.TreeOf(ctx, build3.ResultSHA) != g.TreeOf(ctx, build2.ResultSHA) || g.IsAncestor(ctx, headB, build3.ResultSHA) {
		t.Fatalf("replay should rewrite commits with equal content\n%s", build3.Log)
	}
}
