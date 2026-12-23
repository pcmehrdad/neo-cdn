package meta_test

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/meta"
)

func listStore(t *testing.T) *meta.Store {
	t.Helper()
	s, err := meta.Open(filepath.Join(t.TempDir(), "m.db"), "node-1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.EnsureBucket(t.Context(), "b"); err != nil {
		t.Fatal(err)
	}
	return s
}

func addObject(t *testing.T, s *meta.Store, bucket, key string) {
	t.Helper()
	if _, err := s.UpsertObject(t.Context(), meta.ObjectMeta{
		Bucket: bucket, Key: key, ETag: "e", Size: 1,
		ContentType: "text/plain", UpdatedAt: 1, OriginNodeID: "node-1",
	}); err != nil {
		t.Fatal(err)
	}
}

// Delimiter grouping collapses many rows into one result. If truncation is
// decided from the grouped count rather than from the underlying scan, a large
// folder swallows the whole page and every later key silently disappears while
// IsTruncated still reports false — the client believes it saw the bucket.
func TestDelimiterListingReportsKeysAfterALargeGroup(t *testing.T) {
	s := listStore(t)
	for i := range 1500 {
		addObject(t, s, "b", fmt.Sprintf("photos/%05d.jpg", i))
	}
	tail := []string{"zeta-1.txt", "zeta-2.txt", "zeta-3.txt"}
	for _, k := range tail {
		addObject(t, s, "b", k)
	}

	res, err := s.ListAlive(t.Context(), meta.ListQuery{Bucket: "b", Delimiter: "/", MaxKeys: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.CommonPrefixes) != 1 || res.CommonPrefixes[0] != "photos/" {
		t.Errorf("common prefixes = %v, want [photos/]", res.CommonPrefixes)
	}
	if len(res.Objects) != len(tail) {
		t.Fatalf("returned %d top-level objects, want %d — keys after the rolled-up "+
			"group were dropped", len(res.Objects), len(tail))
	}
	if res.IsTruncated {
		t.Error("IsTruncated set even though everything fit in one page")
	}
}

// Paging through a delimited listing must terminate and must not repeat a
// common prefix, or a client looping on IsTruncated makes no progress.
func TestDelimiterPaginationTerminatesWithoutDuplicates(t *testing.T) {
	s := listStore(t)
	for _, d := range []string{"a", "b", "c", "d"} {
		for i := range 3 {
			addObject(t, s, "b", fmt.Sprintf("%s/%d.txt", d, i))
		}
	}
	addObject(t, s, "b", "loose.txt")

	seenPrefix := map[string]int{}
	seenKey := map[string]int{}
	token := ""
	for round := range 20 {
		res, err := s.ListAlive(t.Context(), meta.ListQuery{
			Bucket: "b", Delimiter: "/", MaxKeys: 2, ContinuationToken: token,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range res.CommonPrefixes {
			seenPrefix[p]++
		}
		for _, o := range res.Objects {
			seenKey[o.Key]++
		}
		if !res.IsTruncated {
			break
		}
		token = res.NextContinuationToken
		if token == "" {
			t.Fatal("IsTruncated with an empty continuation token: client cannot continue")
		}
		if round == 19 {
			t.Fatal("pagination did not terminate")
		}
	}

	for _, d := range []string{"a/", "b/", "c/", "d/"} {
		if seenPrefix[d] != 1 {
			t.Errorf("prefix %q returned %d times, want exactly 1", d, seenPrefix[d])
		}
	}
	if seenKey["loose.txt"] != 1 {
		t.Errorf("loose.txt returned %d times, want exactly 1", seenKey["loose.txt"])
	}
}

// A flat listing must page without dropping or repeating keys.
func TestFlatListingPagesExactlyOnce(t *testing.T) {
	s := listStore(t)
	const total = 250
	for i := range total {
		addObject(t, s, "b", fmt.Sprintf("k/%04d", i))
	}
	seen := map[string]int{}
	token := ""
	for {
		res, err := s.ListAlive(t.Context(), meta.ListQuery{
			Bucket: "b", MaxKeys: 30, ContinuationToken: token,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range res.Objects {
			seen[o.Key]++
		}
		if !res.IsTruncated {
			break
		}
		token = res.NextContinuationToken
	}
	if len(seen) != total {
		t.Fatalf("saw %d distinct keys, want %d", len(seen), total)
	}
	for k, n := range seen {
		if n != 1 {
			t.Errorf("key %s returned %d times", k, n)
		}
	}
}
