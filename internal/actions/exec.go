package actions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/store"
)

// markDirty asks the tracker to resync a repo after a write so the new
// state shows up without waiting for the next poll.
func (s *Service) markDirty(ctx context.Context, ws, repo string) {
	if s.Tracker == nil {
		return
	}
	if r, err := s.Store.Repos().GetByName(ctx, ws, repo); err == nil {
		s.Tracker.MarkDirty(r.ID)
	}
}

func execOpenPR(ctx context.Context, s *Service, a *domain.Action, p Payload) (string, error) {
	gh, err := s.client(ctx, a.WorkspaceID)
	if err != nil {
		return "", err
	}
	owner, branch, _ := strings.Cut(p.Head, ":")
	// the approval binds to exact code: refuse if the branch moved
	headRepo := owner + "/" + repoName(p.Repo)
	if ls, err := s.Store.Landings().ListByItem(ctx, a.ItemID); err == nil {
		for _, l := range ls {
			if l.HeadRef == branch && strings.HasPrefix(strings.ToLower(l.HeadRepo), strings.ToLower(owner)+"/") {
				headRepo = l.HeadRepo
				break
			}
		}
	}
	sha, err := gh.BranchSHA(ctx, headRepo, branch)
	if err != nil {
		return "", fmt.Errorf("look up %s:%s: %w", headRepo, branch, err)
	}
	if sha != p.HeadSHA {
		return "", fmt.Errorf("%w: branch %s moved from %s to %s since approval; request the action again", ErrStale, p.Head, short(p.HeadSHA), short(sha))
	}
	pr, err := gh.CreatePull(ctx, p.Repo, p.Title, p.Body, p.Head, p.Base, p.Draft)
	if err != nil {
		return "", err
	}
	r, err := s.Store.Repos().GetByName(ctx, a.WorkspaceID, p.Repo)
	if err == nil && a.ItemID != "" {
		state := domain.StateOpen
		if pr.Draft {
			state = domain.StateDraft
		}
		l := &domain.Landing{
			WorkspaceID: a.WorkspaceID, ItemID: a.ItemID, RepoID: r.ID, Number: pr.Number,
			Kind: domain.LandingPR, Side: domain.SideUpstream, Role: "whole", State: state,
			Title: pr.Title, Author: pr.User.Login, URL: pr.HTMLURL,
			HeadRepo: headRepo, HeadRef: branch, HeadSHA: sha, BaseRef: p.Base,
			Confirmed: true, LinkEvidence: "opened through upstreamr (action " + a.ID + ")",
			ForgeCreated: pr.CreatedAt, ForgeUpdated: pr.UpdatedAt,
		}
		if err := s.Store.Landings().Upsert(ctx, l); err != nil {
			s.Log.Warn("record opened PR", "err", err)
		}
		s.Tracker.MarkDirty(r.ID)
	}
	return pr.HTMLURL, nil
}

func execOpenIssue(ctx context.Context, s *Service, a *domain.Action, p Payload) (string, error) {
	gh, err := s.client(ctx, a.WorkspaceID)
	if err != nil {
		return "", err
	}
	is, err := gh.CreateIssue(ctx, p.Repo, p.Title, p.Body, p.Labels)
	if err != nil {
		return "", err
	}
	r, err := s.Store.Repos().GetByName(ctx, a.WorkspaceID, p.Repo)
	if err == nil && a.ItemID != "" {
		l := &domain.Landing{
			WorkspaceID: a.WorkspaceID, ItemID: a.ItemID, RepoID: r.ID, Number: is.Number,
			Kind: domain.LandingIssue, Side: domain.SideUpstream, Role: "whole", State: domain.StateOpen,
			Title: is.Title, Author: is.User.Login, URL: is.HTMLURL,
			Confirmed: true, LinkEvidence: "opened through upstreamr (action " + a.ID + ")",
			ForgeCreated: is.CreatedAt, ForgeUpdated: is.UpdatedAt,
		}
		if err := s.Store.Landings().Upsert(ctx, l); err != nil {
			s.Log.Warn("record opened issue", "err", err)
		}
		s.Tracker.MarkDirty(r.ID)
	}
	return is.HTMLURL, nil
}

func execComment(ctx context.Context, s *Service, a *domain.Action, p Payload) (string, error) {
	gh, err := s.client(ctx, a.WorkspaceID)
	if err != nil {
		return "", err
	}
	c, err := gh.CreateComment(ctx, p.Repo, p.Number, p.Body)
	if err != nil {
		return "", err
	}
	s.markDirty(ctx, a.WorkspaceID, p.Repo)
	return c.HTMLURL, nil
}

func execReplyReview(ctx context.Context, s *Service, a *domain.Action, p Payload) (string, error) {
	gh, err := s.client(ctx, a.WorkspaceID)
	if err != nil {
		return "", err
	}
	c, err := gh.ReplyReviewComment(ctx, p.Repo, p.Number, p.CommentID, p.Body)
	if err != nil {
		return "", err
	}
	s.markDirty(ctx, a.WorkspaceID, p.Repo)
	return c.HTMLURL, nil
}

func execUpdate(ctx context.Context, s *Service, a *domain.Action, p Payload) (string, error) {
	gh, err := s.client(ctx, a.WorkspaceID)
	if err != nil {
		return "", err
	}
	fields := map[string]any{}
	if p.Title != "" {
		fields["title"] = p.Title
	}
	if p.Body != "" {
		fields["body"] = p.Body
	}
	is, err := gh.UpdateIssue(ctx, p.Repo, p.Number, fields)
	if err != nil {
		return "", err
	}
	s.markDirty(ctx, a.WorkspaceID, p.Repo)
	return is.HTMLURL, nil
}

func execClose(ctx context.Context, s *Service, a *domain.Action, p Payload) (string, error) {
	gh, err := s.client(ctx, a.WorkspaceID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(p.Body) != "" {
		if _, err := gh.CreateComment(ctx, p.Repo, p.Number, p.Body); err != nil {
			return "", err
		}
	}
	fields := map[string]any{"state": "closed"}
	if p.StateReason != "" {
		fields["state_reason"] = p.StateReason
	}
	is, err := gh.UpdateIssue(ctx, p.Repo, p.Number, fields)
	if err != nil {
		return "", err
	}
	s.markDirty(ctx, a.WorkspaceID, p.Repo)
	return is.HTMLURL, nil
}

// editDesired applies fn to a target's desired set with optimistic
// concurrency, retrying a few times when another writer won.
func (s *Service) editDesired(ctx context.Context, targetID string, fn func([]string) []string) error {
	for range 5 {
		t, err := s.Store.Targets().Get(ctx, targetID)
		if err != nil {
			return err
		}
		next := fn(slices.Clone(t.DesiredSet))
		if slices.Equal(next, t.DesiredSet) {
			return nil
		}
		err = s.Store.Targets().SetDesired(ctx, targetID, next, t.DesiredVersion)
		if errors.Is(err, store.ErrConflict) {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		return err
	}
	return errors.New("desired set kept changing; try again")
}

func execInclude(ctx context.Context, s *Service, a *domain.Action, p Payload) (string, error) {
	err := s.editDesired(ctx, p.TargetID, func(set []string) []string {
		set = slices.DeleteFunc(set, func(x string) bool { return x == p.ChangeID })
		pos := len(set)
		if p.Position > 0 && p.Position-1 < len(set) {
			pos = p.Position - 1
		}
		return slices.Insert(set, pos, p.ChangeID)
	})
	if err != nil {
		return "", err
	}
	s.audit(ctx, a.WorkspaceID, p.ChangeID, "integration.desired_changed", map[string]any{"target": p.TargetID, "include": p.ChangeID})
	return "", nil
}

func execExclude(ctx context.Context, s *Service, a *domain.Action, p Payload) (string, error) {
	err := s.editDesired(ctx, p.TargetID, func(set []string) []string {
		return slices.DeleteFunc(set, func(x string) bool { return x == p.ChangeID })
	})
	if err != nil {
		return "", err
	}
	s.audit(ctx, a.WorkspaceID, p.ChangeID, "integration.desired_changed", map[string]any{"target": p.TargetID, "exclude": p.ChangeID})
	return "", nil
}

func execDrop(ctx context.Context, s *Service, a *domain.Action, p Payload) (string, error) {
	it, err := s.Store.Items().Get(ctx, a.ItemID)
	if err != nil {
		return "", err
	}
	ts, _ := s.Store.Targets().List(ctx, a.WorkspaceID)
	for _, t := range ts {
		if slices.Contains(t.DesiredSet, it.ID) {
			if err := s.editDesired(ctx, t.ID, func(set []string) []string {
				return slices.DeleteFunc(set, func(x string) bool { return x == it.ID })
			}); err != nil {
				return "", err
			}
		}
	}
	it.Archived = true
	if err := s.Store.Items().Update(ctx, it); err != nil {
		return "", err
	}
	return "", nil
}

func repoName(full string) string {
	_, name, _ := strings.Cut(full, "/")
	return name
}

func short(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}
