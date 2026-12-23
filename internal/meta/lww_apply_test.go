package meta_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/meta"
)

// Replication decides whether an incoming version wins by reading the current
// row and then writing. If those are separate statements, two applies racing on
// the same key can both see the old row and the loser can land last — the stale
// version then wins forever and the cluster diverges. The write itself must
// carry the comparison.
func TestConcurrentRemoteApplyKeepsNewestVersion(t *testing.T) {
	const trials = 120
	ctx := context.Background()

	for i := range trials {
		s, err := meta.Open(filepath.Join(t.TempDir(), "m.db"), "node-1")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.EnsureBucket(ctx, "b"); err != nil {
			t.Fatal(err)
		}
		base := meta.ObjectMeta{Bucket: "b", Key: "k", ETag: "v100", Size: 1,
			ContentType: "text/plain", UpdatedAt: 100, OriginNodeID: "n0"}
		if _, err := s.UpsertObjectRemote(ctx, base); err != nil {
			t.Fatal(err)
		}

		newer := base
		newer.ETag, newer.UpdatedAt, newer.OriginNodeID = "v300", 300, "n1"
		older := base
		older.ETag, older.UpdatedAt, older.OriginNodeID = "v200", 200, "n2"

		apply := func(o meta.ObjectMeta, wg *sync.WaitGroup, start <-chan struct{}) {
			defer wg.Done()
			<-start
			if ok, err := s.ShouldApply(ctx, o); err != nil || !ok {
				return
			}
			_, _ = s.UpsertObjectRemote(ctx, o)
		}

		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go apply(newer, &wg, start)
		go apply(older, &wg, start)
		close(start)
		wg.Wait()

		final, err := s.GetObject(ctx, "b", "k")
		_ = s.Close()
		if err != nil {
			t.Fatal(err)
		}
		if final.ETag != "v300" {
			t.Fatalf("trial %d: stale version %q overwrote the newest version", i, final.ETag)
		}
	}
}

// A tombstone must lose to a strictly newer live version and win over an older
// one, whichever order the two arrive in.
func TestRemoteWritesRespectLWWOrdering(t *testing.T) {
	ctx := context.Background()
	newStore := func() *meta.Store {
		s, err := meta.Open(filepath.Join(t.TempDir(), "m.db"), "node-1")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if err := s.EnsureBucket(ctx, "b"); err != nil {
			t.Fatal(err)
		}
		return s
	}
	live := meta.ObjectMeta{Bucket: "b", Key: "k", ETag: "live", Size: 1,
		ContentType: "text/plain", UpdatedAt: 300, OriginNodeID: "n1"}
	stale := meta.FromPayload(meta.ObjectPayload{
		Bucket: "b", Key: "k", Deleted: true,
		UpdatedAt: 200, OriginNodeID: "n2", DeletedAt: 200, DeletedNodeID: "n2",
	})

	t.Run("older tombstone after newer put", func(t *testing.T) {
		s := newStore()
		if _, err := s.UpsertObjectRemote(ctx, live); err != nil {
			t.Fatal(err)
		}
		applied, err := s.TombstoneRemote(ctx, stale)
		if err != nil {
			t.Fatal(err)
		}
		if applied {
			t.Error("older tombstone was applied over a newer live version")
		}
		if _, err := s.GetAlive(ctx, "b", "k"); err != nil {
			t.Errorf("newer live version lost to an older tombstone: %v", err)
		}
	})

	t.Run("older put after newer tombstone", func(t *testing.T) {
		s := newStore()
		newTomb := stale
		newTomb.UpdatedAt = 400
		newTomb.DeletedAt.Int64 = 400
		if _, err := s.TombstoneRemote(ctx, newTomb); err != nil {
			t.Fatal(err)
		}
		oldPut := live
		oldPut.UpdatedAt = 100
		applied, err := s.UpsertObjectRemote(ctx, oldPut)
		if err != nil {
			t.Fatal(err)
		}
		if applied {
			t.Error("older put resurrected an object over a newer tombstone")
		}
	})
}
