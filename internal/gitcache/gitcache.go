// Package gitcache keeps one bare mirror per repo network (an upstream and
// its forks share one object store) and runs the git plumbing that identity
// and reconcile need: patch-id, merge-base, range-diff and merge-tree.
// It shells out to the git CLI, which is the reference implementation.
package gitcache

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Cache manages bare mirrors under a directory.
type Cache struct {
	Dir string
	// Token returns a credential for fetch/push. It may return "".
	Token func() string
	// Ident returns the name and email used for commits upstreamr creates
	// (integration builds). It may be nil.
	Ident func() (name, email string)

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// New creates a cache in dir.
func New(dir string, token func() string) *Cache {
	return &Cache{Dir: dir, Token: token, locks: map[string]*sync.Mutex{}}
}

// Repo is one network mirror.
type Repo struct {
	c       *Cache
	Network string
	Path    string
}

var safeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Open returns (and initialises) the mirror for a network.
func (c *Cache) Open(ctx context.Context, network string) (*Repo, error) {
	path := filepath.Join(c.Dir, safeName.ReplaceAllString(network, "_")+".git")
	r := &Repo{c: c, Network: network, Path: path}
	if _, err := os.Stat(filepath.Join(path, "HEAD")); err == nil {
		return r, nil
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, err
	}
	if _, err := r.git(ctx, nil, "init", "--bare", "-q"); err != nil {
		return nil, err
	}
	for _, kv := range [][2]string{{"gc.auto", "256"}, {"core.logAllRefUpdates", "false"}, {"user.name", "upstreamr"}, {"user.email", "upstreamr@localhost"}} {
		if _, err := r.git(ctx, nil, "config", kv[0], kv[1]); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r *Repo) lock() func() {
	r.c.mu.Lock()
	l, ok := r.c.locks[r.Network]
	if !ok {
		l = &sync.Mutex{}
		r.c.locks[r.Network] = l
	}
	r.c.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// git runs a git command in the mirror.
func (r *Repo) git(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	full := append([]string{"-C", r.Path}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	cmd.Env = append(cmd.Env, r.identEnv()...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), &GitError{Args: redact(args), Stderr: strings.TrimSpace(stderr.String()), Err: err}
	}
	return stdout.Bytes(), nil
}

// identEnv sets a committer (and default author) identity so commit-tree
// works without a git config.
func (r *Repo) identEnv() []string {
	name, email := "upstreamr", "upstreamr@localhost"
	if r.c.Ident != nil {
		if n, e := r.c.Ident(); n != "" && e != "" {
			name, email = n, e
		}
	}
	return []string{"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email, "GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email}
}

// GitError carries git's stderr.
type GitError struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *GitError) Error() string {
	return fmt.Sprintf("git %s: %v: %s", strings.Join(e.Args, " "), e.Err, e.Stderr)
}

func redact(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if strings.Contains(a, "extraheader") || strings.Contains(a, "Authorization") {
			out[i] = "<redacted>"
		} else {
			out[i] = a
		}
	}
	return out
}

func (r *Repo) authArgs() []string {
	if r.c.Token == nil {
		return nil
	}
	tok := r.c.Token()
	if tok == "" {
		return nil
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
	return []string{"-c", "http.extraheader=Authorization: Basic " + basic}
}

// RemoteName is the remote name used for a repo id.
func RemoteName(repoID string) string { return "r-" + safeName.ReplaceAllString(repoID, "_") }

// Fetch fetches refspecs from url into the mirror. Refs land under
// refs/remotes/<remote>/.
func (r *Repo) Fetch(ctx context.Context, remote, url string, refspecs ...string) error {
	defer r.lock()()
	args := append(r.authArgs(), "fetch", "--quiet", "--prune", "--no-tags", "--force", url)
	args = append(args, refspecs...)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	_, err := r.git(ctx, nil, args...)
	return err
}

// FetchBranches mirrors all branches of a repo.
func (r *Repo) FetchBranches(ctx context.Context, remote, url string) error {
	return r.Fetch(ctx, remote, url, fmt.Sprintf("+refs/heads/*:refs/remotes/%s/*", remote))
}

// FetchPulls fetches the heads of the given PR numbers.
func (r *Repo) FetchPulls(ctx context.Context, remote, url string, numbers []int) error {
	if len(numbers) == 0 {
		return nil
	}
	var specs []string
	for _, n := range numbers {
		specs = append(specs, fmt.Sprintf("+refs/pull/%d/head:refs/remotes/%s/pull/%d", n, remote, n))
	}
	// fetch in chunks to keep the command line short
	for len(specs) > 0 {
		k := min(len(specs), 100)
		if err := r.Fetch(ctx, remote, url, specs[:k]...); err != nil {
			return err
		}
		specs = specs[k:]
	}
	return nil
}

// Push pushes refspecs to url (only fork refs, never upstream).
func (r *Repo) Push(ctx context.Context, url string, refspecs ...string) error {
	defer r.lock()()
	args := append(r.authArgs(), "push", "--quiet", "--porcelain", url)
	args = append(args, refspecs...)
	_, err := r.git(ctx, nil, args...)
	return err
}

// RevParse resolves a revision to a SHA. It returns "" when it does not exist.
func (r *Repo) RevParse(ctx context.Context, rev string) string {
	out, err := r.git(ctx, nil, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// HasCommit reports whether sha is present.
func (r *Repo) HasCommit(ctx context.Context, sha string) bool {
	_, err := r.git(ctx, nil, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// MergeBase returns the merge base of a and b.
func (r *Repo) MergeBase(ctx context.Context, a, b string) (string, error) {
	out, err := r.git(ctx, nil, "merge-base", a, b)
	return strings.TrimSpace(string(out)), err
}

// IsAncestor reports whether a is an ancestor of b.
func (r *Repo) IsAncestor(ctx context.Context, a, b string) bool {
	_, err := r.git(ctx, nil, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// RevList lists non-merge commits reachable from include and not from any
// exclude, oldest first.
func (r *Repo) RevList(ctx context.Context, include string, exclude ...string) ([]string, error) {
	args := []string{"rev-list", "--reverse", "--no-merges", include}
	for _, e := range exclude {
		if e != "" {
			args = append(args, "^"+e)
		}
	}
	out, err := r.git(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// CommitPatch holds patch identity for one commit.
type CommitPatch struct {
	SHA          string
	Subject      string
	AuthoredAt   time.Time
	PatchID      string
	FilePatchIDs map[string]string
}

// PatchIDs computes per-commit and per-file stable patch-ids for commits in
// one `git log -p` and one `git patch-id --stable` run.
func (r *Repo) PatchIDs(ctx context.Context, shas []string) (map[string]*CommitPatch, error) {
	out := map[string]*CommitPatch{}
	if len(shas) == 0 {
		return out, nil
	}
	for len(shas) > 0 {
		k := min(len(shas), 200)
		if err := r.patchIDs(ctx, shas[:k], out); err != nil {
			return nil, err
		}
		shas = shas[k:]
	}
	return out, nil
}

const sep = "\x1eUPSTREAMR-COMMIT "

func (r *Repo) patchIDs(ctx context.Context, shas []string, out map[string]*CommitPatch) error {
	args := []string{"log", "--no-walk=unsorted", "-p", "--no-color", "--no-ext-diff", "--full-index", "--format=" + sep + "%H %at %s"}
	args = append(args, shas...)
	raw, err := r.git(ctx, nil, args...)
	if err != nil {
		return err
	}
	// Build one stream for patch-id: each commit whole, plus each file section
	// under a synthetic id, so one patch-id run gives everything.
	var feed bytes.Buffer
	fileKeys := map[string][2]string{} // synthetic id -> (sha, path)
	n := 0
	for _, chunk := range strings.Split(string(raw), sep)[1:] {
		header, body, _ := strings.Cut(chunk, "\n")
		parts := strings.SplitN(header, " ", 3)
		if len(parts) < 2 {
			continue
		}
		sha := parts[0]
		cp := &CommitPatch{SHA: sha, FilePatchIDs: map[string]string{}}
		if len(parts) == 3 {
			cp.Subject = parts[2]
		}
		var at int64
		fmt.Sscan(parts[1], &at)
		cp.AuthoredAt = time.Unix(at, 0).UTC()
		out[sha] = cp
		fmt.Fprintf(&feed, "commit %s\n\n%s\n", sha, body)
		for _, sec := range splitFiles(body) {
			n++
			syn := fmt.Sprintf("%040x", n)
			fileKeys[syn] = [2]string{sha, sec.path}
			fmt.Fprintf(&feed, "commit %s\n\n%s\n", syn, sec.text)
		}
	}
	ids, err := r.git(ctx, feed.Bytes(), "patch-id", "--stable")
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(ids))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		pid, id := f[0], f[1]
		if fk, ok := fileKeys[id]; ok {
			if cp := out[fk[0]]; cp != nil {
				cp.FilePatchIDs[fk[1]] = pid
			}
			continue
		}
		if cp := out[id]; cp != nil {
			cp.PatchID = pid
		}
	}
	return sc.Err()
}

type fileSection struct{ path, text string }

func splitFiles(diff string) []fileSection {
	var out []fileSection
	idx := 0
	lines := strings.SplitAfter(diff, "\n")
	var cur *fileSection
	var b strings.Builder
	flush := func() {
		if cur != nil {
			cur.text = b.String()
			out = append(out, *cur)
		}
		b.Reset()
	}
	for _, l := range lines {
		if strings.HasPrefix(l, "diff --git ") {
			flush()
			cur = &fileSection{path: diffPath(l)}
			idx++
		}
		if cur != nil {
			b.WriteString(l)
		}
	}
	flush()
	return out
}

func diffPath(line string) string {
	// diff --git a/path b/path
	s := strings.TrimSpace(strings.TrimPrefix(line, "diff --git "))
	if i := strings.Index(s, " b/"); i >= 0 {
		return s[i+3:]
	}
	return s
}

// CombinedPatchID returns the stable patch-id of the diff base..head.
func (r *Repo) CombinedPatchID(ctx context.Context, base, head string) (string, error) {
	diff, err := r.git(ctx, nil, "diff", "--no-color", "--no-ext-diff", "--full-index", base, head)
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(diff)) == 0 {
		return "", nil
	}
	feed := append([]byte("commit "+strings.Repeat("0", 40)+"\n\n"), diff...)
	out, err := r.git(ctx, feed, "patch-id", "--stable")
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", nil
	}
	return f[0], nil
}

// Diff returns the unified diff base..head (capped).
func (r *Repo) Diff(ctx context.Context, base, head string, maxBytes int) (string, error) {
	out, err := r.git(ctx, nil, "diff", "--no-color", "--no-ext-diff", "--stat", "--patch", base, head)
	if err != nil {
		return "", err
	}
	if maxBytes > 0 && len(out) > maxBytes {
		return string(out[:maxBytes]) + "\n… (truncated)\n", nil
	}
	return string(out), nil
}

// RangeDiff returns `git range-diff` between two revisions of a change.
func (r *Repo) RangeDiff(ctx context.Context, oldBase, oldHead, newBase, newHead string) (string, error) {
	out, err := r.git(ctx, nil, "range-diff", "--no-color", oldBase+".."+oldHead, newBase+".."+newHead)
	return string(out), err
}

// ErrConflict is returned by MergeTree when the merge conflicts.
var ErrConflict = errors.New("merge conflict")

// MergeTree merges theirs into ours without a worktree and returns the tree.
// On conflict it returns ErrConflict and the conflicting paths.
func (r *Repo) MergeTree(ctx context.Context, ours, theirs string) (string, []string, error) {
	out, err := r.git(ctx, nil, "merge-tree", "--write-tree", "--name-only", "--no-messages", ours, theirs)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err != nil {
		var ge *GitError
		if errors.As(err, &ge) {
			var ee *exec.ExitError
			if errors.As(ge.Err, &ee) && ee.ExitCode() == 1 {
				var files []string
				if len(lines) > 1 {
					files = lines[1:]
				}
				return "", files, ErrConflict
			}
		}
		return "", nil, err
	}
	return lines[0], nil, nil
}

// CommitTree creates a commit with the given parents.
func (r *Repo) CommitTree(ctx context.Context, tree, message string, parents ...string) (string, error) {
	args := []string{"commit-tree", tree, "-m", message}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	out, err := r.git(ctx, nil, args...)
	return strings.TrimSpace(string(out)), err
}

// CherryPick replays one commit onto onto, returning the new commit. It uses
// merge-tree with the commit's parent as merge base, so no worktree is needed.
func (r *Repo) CherryPick(ctx context.Context, onto, commit string) (string, []string, error) {
	parent := r.RevParse(ctx, commit+"^")
	if parent == "" {
		return "", nil, fmt.Errorf("commit %s has no parent", commit)
	}
	out, err := r.git(ctx, nil, "merge-tree", "--write-tree", "--name-only", "--no-messages", "--merge-base="+parent, onto, commit)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err != nil {
		var ge *GitError
		var ee *exec.ExitError
		if errors.As(err, &ge) && errors.As(ge.Err, &ee) && ee.ExitCode() == 1 {
			var files []string
			if len(lines) > 1 {
				files = lines[1:]
			}
			return "", files, ErrConflict
		}
		return "", nil, err
	}
	msg, err := r.git(ctx, nil, "log", "-1", "--format=%B", commit)
	if err != nil {
		return "", nil, err
	}
	authorEnv, err := r.git(ctx, nil, "log", "-1", "--format=%an%x00%ae%x00%aI", commit)
	if err != nil {
		return "", nil, err
	}
	a := strings.Split(strings.TrimSpace(string(authorEnv)), "\x00")
	args := []string{"commit-tree", lines[0], "-p", onto, "-F", "-"}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", r.Path}, args...)...)
	cmd.Stdin = bytes.NewReader(msg)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Env = append(cmd.Env, r.identEnv()...)
	if len(a) == 3 {
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME="+a[0], "GIT_AUTHOR_EMAIL="+a[1], "GIT_AUTHOR_DATE="+a[2])
	}
	res, err := cmd.Output()
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSpace(string(res)), nil, nil
}

// UpdateRef sets a local ref.
func (r *Repo) UpdateRef(ctx context.Context, ref, sha string) error {
	_, err := r.git(ctx, nil, "update-ref", ref, sha)
	return err
}

// TreeOf returns the tree SHA of a commit.
func (r *Repo) TreeOf(ctx context.Context, commit string) string {
	return r.RevParse(ctx, commit+"^{tree}")
}

// ListRefs lists refs under a prefix.
func (r *Repo) ListRefs(ctx context.Context, prefix string) (map[string]string, error) {
	out, err := r.git(ctx, nil, "for-each-ref", "--format=%(refname) %(objectname)", prefix)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 {
			refs[f[0]] = f[1]
		}
	}
	return refs, nil
}

// Subjects returns "sha subject" for commits, useful for `(#123)` matching.
func (r *Repo) Subjects(ctx context.Context, rangeSpec ...string) (map[string]string, error) {
	args := append([]string{"log", "--format=%H %s"}, rangeSpec...)
	out, err := r.git(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		sha, subj, ok := strings.Cut(l, " ")
		if ok {
			m[sha] = subj
		}
	}
	return m, nil
}

// SortedKeys is a small helper for deterministic output.
func SortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
