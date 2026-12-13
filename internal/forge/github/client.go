// Package github is a small GitHub REST client with conditional requests.
// It covers what upstreamr needs: OAuth sign-in, reading repos, PRs, issues,
// reviews, comments, checks and notifications, and the outward writes that
// the executor performs after approval.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrNotModified is returned for a 304 response to a conditional request.
var ErrNotModified = errors.New("not modified")

// APIError is a non-2xx response.
type APIError struct {
	Status  int
	Message string
	URL     string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github %s: %d %s", e.URL, e.Status, e.Message)
}

// IsNotFound reports a 404.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// Client talks to the GitHub REST API with one token.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client

	mu        sync.Mutex
	remaining int
	reset     time.Time
}

// New returns a client for the API at baseURL.
func New(baseURL, token string) *Client {
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: &http.Client{Timeout: 30 * time.Second}, remaining: -1}
}

// Cond carries conditional request headers in and response validators out.
type Cond struct {
	ETag         string
	LastModified string
	// PollInterval is X-Poll-Interval from the notifications API.
	PollInterval time.Duration
}

// RateLimit returns the remaining primary rate limit and its reset time.
func (c *Client) RateLimit() (int, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.remaining, c.reset
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any, cond *Cond) (*http.Response, error) {
	u := path
	if !strings.HasPrefix(path, "http") {
		u = c.BaseURL + path
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "upstreamr")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cond != nil {
		if cond.ETag != "" {
			req.Header.Set("If-None-Match", cond.ETag)
		}
		if cond.LastModified != "" {
			req.Header.Set("If-Modified-Since", cond.LastModified)
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	c.trackRate(resp)
	if cond != nil {
		if et := resp.Header.Get("ETag"); et != "" {
			cond.ETag = et
		}
		if lm := resp.Header.Get("Last-Modified"); lm != "" {
			cond.LastModified = lm
		}
		if pi := resp.Header.Get("X-Poll-Interval"); pi != "" {
			if n, err := strconv.Atoi(pi); err == nil {
				cond.PollInterval = time.Duration(n) * time.Second
			}
		}
	}
	if resp.StatusCode == http.StatusNotModified {
		return resp, ErrNotModified
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
			Errors  []any  `json:"errors"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		_ = json.Unmarshal(raw, &e)
		msg := e.Message
		if len(e.Errors) > 0 {
			b, _ := json.Marshal(e.Errors)
			msg += " " + string(b)
		}
		return resp, &APIError{Status: resp.StatusCode, Message: msg, URL: method + " " + path}
	}
	if out != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil && !errors.Is(err, io.EOF) {
			return resp, err
		}
	}
	return resp, nil
}

func (c *Client) trackRate(resp *http.Response) {
	rem := resp.Header.Get("X-RateLimit-Remaining")
	if rem == "" {
		return
	}
	n, err := strconv.Atoi(rem)
	if err != nil {
		return
	}
	reset, _ := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
	c.mu.Lock()
	c.remaining = n
	c.reset = time.Unix(reset, 0)
	c.mu.Unlock()
}

// getAll follows Link: rel="next" pages up to maxPages.
func getAll[T any](ctx context.Context, c *Client, path string, maxPages int) ([]T, error) {
	var out []T
	next := path
	for i := 0; next != "" && i < maxPages; i++ {
		var page []T
		resp, err := c.do(ctx, http.MethodGet, next, nil, &page, nil)
		if err != nil {
			return out, err
		}
		out = append(out, page...)
		next = nextLink(resp.Header.Get("Link"))
	}
	return out, nil
}

func nextLink(h string) string {
	for _, part := range strings.Split(h, ",") {
		segs := strings.Split(strings.TrimSpace(part), ";")
		if len(segs) < 2 {
			continue
		}
		if strings.TrimSpace(segs[1]) == `rel="next"` {
			return strings.Trim(strings.TrimSpace(segs[0]), "<>")
		}
	}
	return ""
}

func q(v url.Values) string {
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

// ---- types ----

// User is a GitHub account.
type User struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
	Type      string `json:"type"`
}

// IsBot reports a bot account.
func (u User) IsBot() bool { return u.Type == "Bot" || strings.HasSuffix(u.Login, "[bot]") }

// Repo is a repository.
type Repo struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	CloneURL      string `json:"clone_url"`
	HTMLURL       string `json:"html_url"`
	Fork          bool   `json:"fork"`
	Private       bool   `json:"private"`
	Parent        *Repo  `json:"parent"`
	Owner         User   `json:"owner"`
}

// Ref is a PR head or base.
type Ref struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *Repo  `json:"repo"`
}

// Pull is a pull request.
type Pull struct {
	ID             int64      `json:"id"`
	Number         int        `json:"number"`
	State          string     `json:"state"`
	Title          string     `json:"title"`
	Body           string     `json:"body"`
	Draft          bool       `json:"draft"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	HTMLURL        string     `json:"html_url"`
	User           User       `json:"user"`
	Head           Ref        `json:"head"`
	Base           Ref        `json:"base"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	ClosedAt       *time.Time `json:"closed_at"`
}

// Issue is an issue (or a PR seen through the issues API).
type Issue struct {
	ID          int64  `json:"id"`
	Number      int    `json:"number"`
	State       string `json:"state"`
	StateReason string `json:"state_reason"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	HTMLURL     string `json:"html_url"`
	User        User   `json:"user"`
	Comments    int    `json:"comments"`
	PullRequest *struct {
		URL      string     `json:"url"`
		MergedAt *time.Time `json:"merged_at"`
	} `json:"pull_request"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
}

// IsPull reports whether the issue is a PR.
func (i Issue) IsPull() bool { return i.PullRequest != nil }

// Review is a PR review.
type Review struct {
	ID          int64     `json:"id"`
	User        User      `json:"user"`
	Body        string    `json:"body"`
	State       string    `json:"state"` // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED, PENDING
	HTMLURL     string    `json:"html_url"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// Comment is an issue comment or a review comment.
type Comment struct {
	ID          int64     `json:"id"`
	User        User      `json:"user"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	Path        string    `json:"path"`
	Line        int       `json:"line"`
	InReplyToID int64     `json:"in_reply_to_id"`
	CommitID    string    `json:"commit_id"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// CheckRun is a check run.
type CheckRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	HTMLURL    string `json:"html_url"`
	App        struct {
		Slug string `json:"slug"`
	} `json:"app"`
	Output struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

// Notification is a notifications API thread.
type Notification struct {
	ID         string    `json:"id"`
	Reason     string    `json:"reason"`
	Unread     bool      `json:"unread"`
	UpdatedAt  time.Time `json:"updated_at"`
	Repository Repo      `json:"repository"`
	Subject    struct {
		Title string `json:"title"`
		URL   string `json:"url"`
		Type  string `json:"type"` // PullRequest, Issue, CheckSuite, ...
	} `json:"subject"`
}

// SubjectNumber extracts the PR or issue number from the subject URL.
func (n Notification) SubjectNumber() int {
	i := strings.LastIndex(n.Subject.URL, "/")
	if i < 0 {
		return 0
	}
	v, _ := strconv.Atoi(n.Subject.URL[i+1:])
	return v
}

// ---- reads ----

// CurrentUser returns the token's user.
func (c *Client) CurrentUser(ctx context.Context) (*User, string, error) {
	var u User
	resp, err := c.do(ctx, http.MethodGet, "/user", nil, &u, nil)
	if err != nil {
		return nil, "", err
	}
	return &u, resp.Header.Get("X-OAuth-Scopes"), nil
}

// GetRepo fetches a repo by full name.
func (c *Client) GetRepo(ctx context.Context, fullName string) (*Repo, error) {
	var r Repo
	_, err := c.do(ctx, http.MethodGet, "/repos/"+fullName, nil, &r, nil)
	return &r, err
}

// GetRepoByID fetches a repo by its immutable id (follows renames).
func (c *Client) GetRepoByID(ctx context.Context, id int64) (*Repo, error) {
	var r Repo
	_, err := c.do(ctx, http.MethodGet, "/repositories/"+strconv.FormatInt(id, 10), nil, &r, nil)
	return &r, err
}

// ListPulls lists PRs, most recently updated first, with a conditional
// request on the first page.
func (c *Client) ListPulls(ctx context.Context, repo string, state string, perPage, page int, cond *Cond) ([]Pull, error) {
	v := url.Values{"state": {state}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {strconv.Itoa(perPage)}, "page": {strconv.Itoa(page)}}
	var out []Pull
	_, err := c.do(ctx, http.MethodGet, "/repos/"+repo+"/pulls"+q(v), nil, &out, cond)
	return out, err
}

// ListIssues lists issues (including PRs) updated since a time, optionally
// created by one user.
func (c *Client) ListIssues(ctx context.Context, repo, creator string, since time.Time, cond *Cond) ([]Issue, error) {
	v := url.Values{"state": {"all"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {"100"}}
	if creator != "" {
		v.Set("creator", creator)
	}
	if !since.IsZero() {
		v.Set("since", since.UTC().Format(time.RFC3339))
	}
	path := "/repos/" + repo + "/issues" + q(v)
	var first []Issue
	resp, err := c.do(ctx, http.MethodGet, path, nil, &first, cond)
	if err != nil {
		return nil, err
	}
	next := nextLink(resp.Header.Get("Link"))
	if next == "" {
		return first, nil
	}
	rest, err := getAll[Issue](ctx, c, next, 9)
	return append(first, rest...), err
}

// GetPull fetches a PR.
func (c *Client) GetPull(ctx context.Context, repo string, n int, cond *Cond) (*Pull, error) {
	var p Pull
	_, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, n), nil, &p, cond)
	return &p, err
}

// GetIssue fetches an issue.
func (c *Client) GetIssue(ctx context.Context, repo string, n int) (*Issue, error) {
	var i Issue
	_, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d", repo, n), nil, &i, nil)
	return &i, err
}

// ListReviews lists PR reviews.
func (c *Client) ListReviews(ctx context.Context, repo string, n int) ([]Review, error) {
	return getAll[Review](ctx, c, fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100", repo, n), 5)
}

// ListReviewComments lists inline review comments.
func (c *Client) ListReviewComments(ctx context.Context, repo string, n int) ([]Comment, error) {
	return getAll[Comment](ctx, c, fmt.Sprintf("/repos/%s/pulls/%d/comments?per_page=100", repo, n), 5)
}

// ListIssueComments lists conversation comments on an issue or PR.
func (c *Client) ListIssueComments(ctx context.Context, repo string, n int) ([]Comment, error) {
	return getAll[Comment](ctx, c, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", repo, n), 5)
}

// CheckRuns lists check runs for a ref.
func (c *Client) CheckRuns(ctx context.Context, repo, ref string) ([]CheckRun, error) {
	var out struct {
		CheckRuns []CheckRun `json:"check_runs"`
	}
	_, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=100", repo, ref), nil, &out, nil)
	return out.CheckRuns, err
}

// CombinedStatus returns the legacy commit status state.
func (c *Client) CombinedStatus(ctx context.Context, repo, ref string) (string, int, error) {
	var out struct {
		State      string `json:"state"`
		TotalCount int    `json:"total_count"`
	}
	_, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/status", repo, ref), nil, &out, nil)
	return out.State, out.TotalCount, err
}

// CIState combines check runs and statuses into success | failure | pending | none.
func (c *Client) CIState(ctx context.Context, repo, ref string) (string, []CheckRun, error) {
	runs, err := c.CheckRuns(ctx, repo, ref)
	if err != nil {
		return "", nil, err
	}
	status, count, err := c.CombinedStatus(ctx, repo, ref)
	if err != nil {
		return "", runs, err
	}
	return SummarizeCI(runs, status, count), runs, nil
}

// SummarizeCI reduces check runs and a combined status to one state.
func SummarizeCI(runs []CheckRun, status string, statusCount int) string {
	if len(runs) == 0 && statusCount == 0 {
		return "none"
	}
	state := "success"
	for _, r := range runs {
		switch {
		case r.Status != "completed":
			if state == "success" {
				state = "pending"
			}
		case r.Conclusion == "failure" || r.Conclusion == "timed_out" || r.Conclusion == "cancelled" || r.Conclusion == "action_required" || r.Conclusion == "startup_failure":
			return "failure"
		}
	}
	if statusCount > 0 {
		switch status {
		case "failure", "error":
			return "failure"
		case "pending":
			if state == "success" {
				state = "pending"
			}
		}
	}
	return state
}

// Notifications polls the notifications API with If-Modified-Since.
func (c *Client) Notifications(ctx context.Context, cond *Cond) ([]Notification, error) {
	var out []Notification
	_, err := c.do(ctx, http.MethodGet, "/notifications?all=false&per_page=50", nil, &out, cond)
	return out, err
}

// ---- writes (executor only) ----

// CreatePull opens a PR. head is "owner:branch" for cross-repo PRs.
func (c *Client) CreatePull(ctx context.Context, repo, title, body, head, base string, draft bool) (*Pull, error) {
	var p Pull
	_, err := c.do(ctx, http.MethodPost, "/repos/"+repo+"/pulls", map[string]any{"title": title, "body": body, "head": head, "base": base, "draft": draft, "maintainer_can_modify": true}, &p, nil)
	return &p, err
}

// CreateIssue opens an issue.
func (c *Client) CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error) {
	payload := map[string]any{"title": title, "body": body}
	if len(labels) > 0 {
		payload["labels"] = labels
	}
	var i Issue
	_, err := c.do(ctx, http.MethodPost, "/repos/"+repo+"/issues", payload, &i, nil)
	return &i, err
}

// CreateComment posts an issue or PR conversation comment.
func (c *Client) CreateComment(ctx context.Context, repo string, n int, body string) (*Comment, error) {
	var cm Comment
	_, err := c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, n), map[string]any{"body": body}, &cm, nil)
	return &cm, err
}

// ReplyReviewComment replies in a review comment thread.
func (c *Client) ReplyReviewComment(ctx context.Context, repo string, n int, commentID int64, body string) (*Comment, error) {
	var cm Comment
	_, err := c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/comments/%d/replies", repo, n, commentID), map[string]any{"body": body}, &cm, nil)
	return &cm, err
}

// UpdateIssue edits an issue or PR (title, body, state). For PRs the issues
// endpoint edits title, body and state too.
func (c *Client) UpdateIssue(ctx context.Context, repo string, n int, fields map[string]any) (*Issue, error) {
	var i Issue
	_, err := c.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/issues/%d", repo, n), fields, &i, nil)
	return &i, err
}

// ---- OAuth (web flow) ----

// OAuth is the GitHub OAuth App configuration.
type OAuth struct {
	ClientID     string
	ClientSecret string
	WebURL       string // https://github.com
	RedirectURL  string
	Scopes       string
	HTTP         *http.Client
}

// AuthorizeURL returns the URL to send the user to.
func (o OAuth) AuthorizeURL(state string) string {
	v := url.Values{"client_id": {o.ClientID}, "redirect_uri": {o.RedirectURL}, "scope": {o.Scopes}, "state": {state}, "allow_signup": {"false"}}
	return strings.TrimRight(o.WebURL, "/") + "/login/oauth/authorize?" + v.Encode()
}

// Exchange trades a code for an access token. It returns the token and scopes.
func (o OAuth) Exchange(ctx context.Context, code string) (string, string, error) {
	v := url.Values{"client_id": {o.ClientID}, "client_secret": {o.ClientSecret}, "code": {code}, "redirect_uri": {o.RedirectURL}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(o.WebURL, "/")+"/login/oauth/access_token", strings.NewReader(v.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	hc := o.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", "", err
	}
	if out.Error != "" {
		return "", "", fmt.Errorf("github oauth: %s: %s", out.Error, out.Description)
	}
	return out.AccessToken, out.Scope, nil
}

// BranchSHA returns the commit a branch points at.
func (c *Client) BranchSHA(ctx context.Context, repo, branch string) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	_, err := c.do(ctx, http.MethodGet, "/repos/"+repo+"/git/ref/heads/"+escapeSegments(branch), nil, &ref, nil)
	return ref.Object.SHA, err
}

func escapeSegments(p string) string {
	parts := strings.Split(p, "/")
	for i, x := range parts {
		parts[i] = url.PathEscape(x)
	}
	return strings.Join(parts, "/")
}
