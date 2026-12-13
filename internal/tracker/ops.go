package tracker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/store"
)

// Ledger operations shared by the REST API and the MCP server. "by" names
// the actor: "user:<id>" or "agent:<id>".

// ErrInvalid is returned for a bad request.
var ErrInvalid = errors.New("invalid request")

func (t *Tracker) touch(ctx context.Context, ws string, ids ...string) {
	for _, id := range ids {
		if id == "" {
			continue
		}
		if err := t.Recompute(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Log.Warn("recompute", "item", id, "err", err)
		}
		t.Bus.Publish(bus.Event{Topic: "item", WorkspaceID: ws, ID: id})
	}
}

// LinkLanding moves (or confirms) a landing onto an item. When the old item
// is left without landings it is archived, so the link can be undone by
// moving the landing back.
func (t *Tracker) LinkLanding(ctx context.Context, ws, landingID, itemID, by string) error {
	l, err := t.Store.Landings().Get(ctx, landingID)
	if err != nil {
		return err
	}
	it, err := t.Store.Items().Get(ctx, itemID)
	if err != nil {
		return err
	}
	if l.WorkspaceID != ws || it.WorkspaceID != ws {
		return store.ErrNotFound
	}
	old := l.ItemID
	if err := t.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.Landings().Move(ctx, landingID, itemID); err != nil {
			return err
		}
		if old != itemID {
			if err := archiveIfEmpty(ctx, tx, old); err != nil {
				return err
			}
			if it.Archived {
				it.Archived = false
				if err := tx.Items().Update(ctx, it); err != nil {
					return err
				}
			}
		}
		// feedback follows the landing
		fbs, err := tx.Feedback().ListByItem(ctx, old, false)
		if err != nil {
			return err
		}
		for _, f := range fbs {
			if f.LandingID == landingID {
				f.ItemID = itemID
				if _, err := tx.Feedback().Upsert(ctx, &f); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	t.appendEvent(ctx, ws, itemID, "landing.linked", map[string]string{"landing": l.URL, "from_item": old, "by": by})
	if old != itemID {
		t.appendEvent(ctx, ws, old, "landing.moved", map[string]string{"landing": l.URL, "to_item": itemID, "by": by})
	}
	t.touch(ctx, ws, itemID, old)
	return nil
}

func archiveIfEmpty(ctx context.Context, tx store.Store, itemID string) error {
	ls, err := tx.Landings().ListByItem(ctx, itemID)
	if err != nil {
		return err
	}
	if len(ls) > 0 {
		return nil
	}
	it, err := tx.Items().Get(ctx, itemID)
	if err != nil {
		return err
	}
	it.Archived = true
	delete(it.Conditions, "LinkSuggested")
	return tx.Items().Update(ctx, it)
}

// UnlinkLanding moves a landing to a new item of its own.
func (t *Tracker) UnlinkLanding(ctx context.Context, ws, landingID, by string) (*domain.Item, error) {
	l, err := t.Store.Landings().Get(ctx, landingID)
	if err != nil || l.WorkspaceID != ws {
		return nil, store.ErrNotFound
	}
	old, err := t.Store.Items().Get(ctx, l.ItemID)
	if err != nil {
		return nil, err
	}
	kind := domain.KindChange
	if l.Kind == domain.LandingIssue {
		kind = domain.KindIssue
	}
	it := &domain.Item{WorkspaceID: ws, Kind: kind, Title: l.Title, Category: old.Category, CreatedBy: by, Conditions: domain.Conditions{}}
	if err := t.Store.Items().Create(ctx, it); err != nil {
		return nil, err
	}
	if err := t.LinkLanding(ctx, ws, landingID, it.ID, by); err != nil {
		return nil, err
	}
	return it, nil
}

// AcceptSuggestion merges an auto-created item into the suggested one.
func (t *Tracker) AcceptSuggestion(ctx context.Context, ws, itemID, by string) (string, error) {
	it, err := t.Store.Items().Get(ctx, itemID)
	if err != nil || it.WorkspaceID != ws {
		return "", store.ErrNotFound
	}
	sug := it.Conditions["LinkSuggested"]
	if !sug.Status || sug.Reason == "" {
		return "", fmt.Errorf("%w: no link suggestion on this item", ErrInvalid)
	}
	ls, err := t.Store.Landings().ListByItem(ctx, itemID)
	if err != nil {
		return "", err
	}
	for _, l := range ls {
		if err := t.LinkLanding(ctx, ws, l.ID, sug.Reason, by); err != nil {
			return "", err
		}
	}
	return sug.Reason, nil
}

// DismissSuggestion removes a link suggestion.
func (t *Tracker) DismissSuggestion(ctx context.Context, ws, itemID string) error {
	it, err := t.Store.Items().Get(ctx, itemID)
	if err != nil || it.WorkspaceID != ws {
		return store.ErrNotFound
	}
	it.Conditions.Set("LinkSuggested", false, "Dismissed", "", time.Now().UTC())
	if err := t.Store.Items().Update(ctx, it); err != nil {
		return err
	}
	t.touch(ctx, ws, itemID)
	return nil
}

// AddNote appends to an item's decision log.
func (t *Tracker) AddNote(ctx context.Context, ws, itemID, kind, body, by string) (*domain.Note, error) {
	switch kind {
	case "intent", "decision", "note":
	case "":
		kind = "note"
	default:
		return nil, fmt.Errorf("%w: kind must be intent, decision or note", ErrInvalid)
	}
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("%w: empty note", ErrInvalid)
	}
	it, err := t.Store.Items().Get(ctx, itemID)
	if err != nil || it.WorkspaceID != ws {
		return nil, store.ErrNotFound
	}
	n := &domain.Note{WorkspaceID: ws, ItemID: itemID, Author: by, Kind: kind, Body: body}
	if err := t.Store.Notes().Create(ctx, n); err != nil {
		return nil, err
	}
	if kind == "intent" {
		it.Intent = body
		if err := t.Store.Items().Update(ctx, it); err != nil {
			return nil, err
		}
	}
	t.appendEvent(ctx, ws, itemID, "note."+kind, map[string]string{"by": by})
	t.Bus.Publish(bus.Event{Topic: "item", WorkspaceID: ws, ID: itemID})
	return n, nil
}

// LinkItems links two items (for example change fixes issue).
func (t *Tracker) LinkItems(ctx context.Context, ws, from, to string, kind domain.ItemLinkKind, by string) error {
	switch kind {
	case domain.LinkFixes, domain.LinkRelated, domain.LinkSupersededBy:
	default:
		return fmt.Errorf("%w: link kind must be fixes, related or superseded_by", ErrInvalid)
	}
	a, err := t.Store.Items().Get(ctx, from)
	if err != nil || a.WorkspaceID != ws {
		return store.ErrNotFound
	}
	b, err := t.Store.Items().Get(ctx, to)
	if err != nil || b.WorkspaceID != ws {
		return store.ErrNotFound
	}
	if err := t.Store.Items().Link(ctx, &domain.ItemLink{WorkspaceID: ws, FromItem: from, ToItem: to, Kind: kind}); err != nil {
		return err
	}
	t.appendEvent(ctx, ws, from, "item.linked", map[string]string{"to": to, "kind": string(kind), "by": by})
	t.touch(ctx, ws, from, to)
	return nil
}

// UnlinkItems removes a link between items.
func (t *Tracker) UnlinkItems(ctx context.Context, ws, from, to string, kind domain.ItemLinkKind) error {
	if err := t.Store.Items().Unlink(ctx, from, to, kind); err != nil {
		return err
	}
	t.touch(ctx, ws, from, to)
	return nil
}

// SetFeedbackState marks feedback addressed, wontfix, needs_human or open.
func (t *Tracker) SetFeedbackState(ctx context.Context, ws, feedbackID string, state domain.FeedbackState, revision, by string) (*domain.Feedback, error) {
	switch state {
	case domain.FeedbackOpen, domain.FeedbackAddressed, domain.FeedbackWontfix, domain.FeedbackHuman:
	default:
		return nil, fmt.Errorf("%w: state must be open, addressed, wontfix or needs_human", ErrInvalid)
	}
	f, err := t.Store.Feedback().Get(ctx, feedbackID)
	if err != nil || f.WorkspaceID != ws {
		return nil, store.ErrNotFound
	}
	if state == domain.FeedbackAddressed && revision == "" {
		if it, err := t.Store.Items().Get(ctx, f.ItemID); err == nil {
			revision = it.CurrentRevisionID
		}
	}
	if err := t.Store.Feedback().SetState(ctx, feedbackID, state, revision); err != nil {
		return nil, err
	}
	f.State, f.AddressedInRevision = state, revision
	t.appendEvent(ctx, ws, f.ItemID, "feedback."+string(state), map[string]string{"id": feedbackID, "by": by})
	t.touch(ctx, ws, f.ItemID)
	return f, nil
}

// RegisterItem creates an item, or attaches landings to an existing one.
// Landings are given as URLs or "owner/repo#123".
func (t *Tracker) RegisterItem(ctx context.Context, ws string, existingID string, kind domain.ItemKind, title, intent string, landings []string, by string) (*domain.Item, []string, error) {
	var it *domain.Item
	var err error
	if existingID != "" {
		it, err = t.Store.Items().Get(ctx, existingID)
		if err != nil || it.WorkspaceID != ws {
			return nil, nil, store.ErrNotFound
		}
	} else {
		if kind != domain.KindChange && kind != domain.KindIssue {
			return nil, nil, fmt.Errorf("%w: kind must be change or issue", ErrInvalid)
		}
		if strings.TrimSpace(title) == "" {
			return nil, nil, fmt.Errorf("%w: title is required", ErrInvalid)
		}
		w, err := t.Store.Workspaces().Get(ctx, ws)
		if err != nil {
			return nil, nil, err
		}
		it = &domain.Item{WorkspaceID: ws, Kind: kind, Title: title, Intent: intent, Category: Categorize(w.Settings.Categories, title), CreatedBy: by, Conditions: domain.Conditions{}, StageSince: time.Now().UTC()}
		if err := t.Store.Items().Create(ctx, it); err != nil {
			return nil, nil, err
		}
		if intent != "" {
			_ = t.Store.Notes().Create(ctx, &domain.Note{WorkspaceID: ws, ItemID: it.ID, Author: by, Kind: "intent", Body: intent})
		}
		t.appendEvent(ctx, ws, it.ID, "item.registered", map[string]string{"by": by})
	}
	var warnings []string
	for _, ref := range landings {
		repoName, n, err := ParseRef(ref)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		r, err := t.Store.Repos().GetByName(ctx, ws, repoName)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: repo %s is not watched", ref, repoName))
			continue
		}
		l, err := t.Store.Landings().GetByNumber(ctx, r.ID, n)
		if errors.Is(err, store.ErrNotFound) {
			// not synced yet: create a placeholder landing; sync fills it in
			l = &domain.Landing{WorkspaceID: ws, ItemID: it.ID, RepoID: r.ID, Number: n, Kind: domain.LandingPR, Side: sideOf(r), State: domain.StateOpen, Confirmed: true, LinkEvidence: "registered by " + by,
				URL: fmt.Sprintf("https://github.com/%s/pull/%d", r.FullName, n)}
			if it.Kind == domain.KindIssue {
				l.Kind = domain.LandingIssue
				l.URL = fmt.Sprintf("https://github.com/%s/issues/%d", r.FullName, n)
			}
			if err := t.Store.Landings().Upsert(ctx, l); err != nil {
				return nil, nil, err
			}
			t.MarkDirty(r.ID)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if err := t.LinkLanding(ctx, ws, l.ID, it.ID, by); err != nil {
			return nil, nil, err
		}
	}
	t.touch(ctx, ws, it.ID)
	it, _ = t.Store.Items().Get(ctx, it.ID)
	return it, warnings, nil
}

func sideOf(r *domain.Repo) domain.Side {
	if r.Role == domain.RoleFork {
		return domain.SideFork
	}
	return domain.SideUpstream
}

// ParseRef parses "https://github.com/o/r/pull/1", ".../issues/1" or "o/r#1".
func ParseRef(ref string) (string, int, error) {
	ref = strings.TrimSpace(ref)
	if m := urlRefRe.FindStringSubmatch(ref); m != nil {
		var n int
		fmt.Sscan(m[2], &n)
		return m[1], n, nil
	}
	if repo, num, ok := strings.Cut(ref, "#"); ok && strings.Count(repo, "/") == 1 {
		var n int
		if _, err := fmt.Sscan(num, &n); err == nil && n > 0 {
			return repo, n, nil
		}
	}
	return "", 0, fmt.Errorf("%w: cannot parse %q (want a PR/issue URL or owner/repo#123)", ErrInvalid, ref)
}

// UpdateItem edits user-editable fields.
func (t *Tracker) UpdateItem(ctx context.Context, ws, id string, fn func(*domain.Item) error) (*domain.Item, error) {
	it, err := t.Store.Items().Get(ctx, id)
	if err != nil || it.WorkspaceID != ws {
		return nil, store.ErrNotFound
	}
	if err := fn(it); err != nil {
		return nil, err
	}
	if err := t.Store.Items().Update(ctx, it); err != nil {
		return nil, err
	}
	t.touch(ctx, ws, id)
	return t.Store.Items().Get(ctx, id)
}

var urlRefRe = regexp.MustCompile(`github\.com/([\w.-]+/[\w.-]+)/(?:pull|issues)/(\d+)`)
