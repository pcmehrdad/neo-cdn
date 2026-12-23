package meta_test

import (
	"database/sql"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/meta"
)

func TestLWW(t *testing.T) {
	a := meta.ObjectMeta{UpdatedAt: 100, OriginNodeID: "node-a"}
	b := meta.ObjectMeta{UpdatedAt: 101, OriginNodeID: "node-b"}
	if !meta.Wins(b, a, true) || meta.Wins(a, b, true) {
		t.Fatal("newer time should win")
	}
	c := meta.ObjectMeta{UpdatedAt: 100, OriginNodeID: "node-c"}
	if !meta.Wins(c, a, true) {
		t.Fatal("higher node id should win on tie")
	}
	tomb := meta.ObjectMeta{
		Deleted: true, UpdatedAt: 200, OriginNodeID: "node-a",
		DeletedAt: sql.NullInt64{Int64: 200, Valid: true}, DeletedNodeID: sql.NullString{String: "node-a", Valid: true},
	}
	if !meta.Wins(tomb, b, true) {
		t.Fatal("newer tombstone should win")
	}
	if !meta.Wins(a, meta.ObjectMeta{}, false) {
		t.Fatal("missing current loses")
	}
}
