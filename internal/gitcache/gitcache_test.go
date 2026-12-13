package gitcache

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// work is a non-bare scratch repo used to produce commits.
type work struct {
	t   *testing.T
	dir string
}

func newWork(t *testing.T) *work {
	t.Helper()
	w := &work{t: t, dir: t.TempDir()}
	w.git("init", "-q", "-b", "main")
	w.git("config", "user.email", "t@example.com")
	w.git("config", "user.name", "t")
	return w
}

func (w *work) git(args ...string) string {
	w.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", w.dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *work) commit(file, content, msg string) string {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, file), []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
	w.git("add", file)
	w.git("commit", "-q", "-m", msg)
	return w.git("rev-parse", "HEAD")
}

func TestPatchIdentity(t *testing.T) {
	ctx := context.Background()
	w := newWork(t)
	w.commit("a.txt", "one\n", "base")
	base1 := w.git("rev-parse", "HEAD")
	w.git("checkout", "-q", "-b", "feature")
	c1 := w.commit("b.txt", "feature\n", "feat: add b")
	c2 := w.commit("a.txt", "one\ntwo\n", "feat: extend a")
	// upstream moves on
	w.git("checkout", "-q", "main")
	w.commit("c.txt", "upstream\n", "upstream change")
	base2 := w.git("rev-parse", "HEAD")
	// rebased copy of the feature
	w.git("checkout", "-q", "-b", "rebased", "feature")
	w.git("rebase", "-q", "main")
	r1 := w.git("rev-parse", "HEAD~1")
	r2 := w.git("rev-parse", "HEAD")

	c := New(t.TempDir(), nil)
	repo, err := c.Open(ctx, "net")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.FetchBranches(ctx, "r-x", w.dir); err != nil {
		t.Fatal(err)
	}
	if repo.RevParse(ctx, "refs/remotes/r-x/feature") != c2 {
		t.Fatal("fetch did not mirror branches")
	}
	commits, err := repo.RevList(ctx, "refs/remotes/r-x/feature", "refs/remotes/r-x/main")
	if err != nil || len(commits) != 2 || commits[0] != c1 {
		t.Fatalf("revlist %v %v", commits, err)
	}
	pids, err := repo.PatchIDs(ctx, []string{c1, c2, r1, r2})
	if err != nil {
		t.Fatal(err)
	}
	if pids[c1].PatchID == "" || pids[c1].PatchID != pids[r1].PatchID || pids[c2].PatchID != pids[r2].PatchID {
		t.Fatalf("rebase must keep patch-ids: %+v", pids)
	}
	if pids[c1].PatchID == pids[c2].PatchID {
		t.Fatal("different commits must differ")
	}
	if pids[c1].FilePatchIDs["b.txt"] == "" || pids[c1].Subject != "feat: add b" {
		t.Fatalf("file patch ids / subject: %+v", pids[c1])
	}
	comb1, _ := repo.CombinedPatchID(ctx, base1, c2)
	comb2, _ := repo.CombinedPatchID(ctx, base2, r2)
	if comb1 == "" || comb1 != comb2 {
		t.Fatal("combined patch-id must survive rebase")
	}

	// merge-tree onto upstream: clean
	tree, _, err := repo.MergeTree(ctx, base2, c2)
	if err != nil || tree == "" {
		t.Fatalf("merge-tree: %v", err)
	}
	mc, err := repo.CommitTree(ctx, tree, "merge feature", base2, c2)
	if err != nil || !repo.IsAncestor(ctx, c2, mc) {
		t.Fatalf("commit-tree: %v", err)
	}
	// cherry-pick replay
	np, _, err := repo.CherryPick(ctx, base2, c1)
	if err != nil {
		t.Fatal(err)
	}
	pp, _ := repo.PatchIDs(ctx, []string{np})
	if pp[np].PatchID != pids[c1].PatchID {
		t.Fatal("cherry-pick must keep patch-id")
	}
}

func TestMergeConflict(t *testing.T) {
	ctx := context.Background()
	w := newWork(t)
	w.commit("a.txt", "one\n", "base")
	w.git("checkout", "-q", "-b", "x")
	x := w.commit("a.txt", "x\n", "x")
	w.git("checkout", "-q", "main")
	m := w.commit("a.txt", "m\n", "m")
	c := New(t.TempDir(), nil)
	repo, _ := c.Open(ctx, "net")
	if err := repo.FetchBranches(ctx, "r", w.dir); err != nil {
		t.Fatal(err)
	}
	_, files, err := repo.MergeTree(ctx, m, x)
	if !errors.Is(err, ErrConflict) || len(files) != 1 || files[0] != "a.txt" {
		t.Fatalf("want conflict on a.txt, got %v %v", files, err)
	}
}
