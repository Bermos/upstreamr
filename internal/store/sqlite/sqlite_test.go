package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/store"
	"github.com/Bermos/upstreamr/internal/store/sqlite"
	"github.com/Bermos/upstreamr/internal/store/storetest"
)

func TestContract(t *testing.T) {
	storetest.Run(t, func(t *testing.T) store.Store {
		s, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		return s
	})
}

func TestMemoryAndBackup(t *testing.T) {
	ctx := context.Background()
	s, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Workspaces().Create(ctx, &domain.Workspace{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "backup.db")
	if err := s.Backup(ctx, out); err != nil {
		t.Fatal(err)
	}
	b, err := sqlite.Open(ctx, out)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.Workspaces().GetByName(ctx, "x"); err != nil {
		t.Fatal(err)
	}
}
