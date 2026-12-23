package meta

// VersionTuple is the LWW ordering key for an object version.
func (o ObjectMeta) VersionTuple() (t int64, node string) {
	if o.Deleted {
		t = o.UpdatedAt
		if o.DeletedAt.Valid {
			t = o.DeletedAt.Int64
		}
		node = o.OriginNodeID
		if o.DeletedNodeID.Valid {
			node = o.DeletedNodeID.String
		}
		return t, node
	}
	return o.UpdatedAt, o.OriginNodeID
}

// Wins reports whether incoming should replace current (LWW).
// Missing current always loses to incoming.
func Wins(incoming, current ObjectMeta, hasCurrent bool) bool {
	if !hasCurrent {
		return true
	}
	it, in := incoming.VersionTuple()
	ct, cn := current.VersionTuple()
	if it > ct {
		return true
	}
	if it < ct {
		return false
	}
	return in > cn
}
