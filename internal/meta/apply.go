package meta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// ParseEventPayload decodes a sync event payload into ObjectMeta.
func ParseEventPayload(ev SyncEvent) (ObjectMeta, error) {
	var p ObjectPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return ObjectMeta{}, fmt.Errorf("decode payload: %w", err)
	}
	// Legacy DELETE shape: {"bucket","key","deleted_at","node_id"}
	if ev.OpType == "DELETE" && !p.Deleted {
		var legacy struct {
			Bucket    string `json:"bucket"`
			Key       string `json:"key"`
			DeletedAt int64  `json:"deleted_at"`
			NodeID    string `json:"node_id"`
		}
		if err := json.Unmarshal(ev.Payload, &legacy); err == nil && legacy.DeletedAt > 0 {
			p = ObjectPayload{
				Bucket: legacy.Bucket, Key: legacy.Key, Deleted: true,
				UpdatedAt: legacy.DeletedAt, OriginNodeID: legacy.NodeID,
				DeletedAt: legacy.DeletedAt, DeletedNodeID: legacy.NodeID,
			}
		}
	}
	if p.Bucket == "" {
		p.Bucket = ev.Bucket
	}
	if p.Key == "" {
		p.Key = ev.ObjectKey
	}
	if ev.OpType == "DELETE" {
		p.Deleted = true
		if p.DeletedAt == 0 {
			p.DeletedAt = p.UpdatedAt
		}
		if p.DeletedNodeID == "" {
			p.DeletedNodeID = p.OriginNodeID
		}
		if p.OriginNodeID == "" {
			p.OriginNodeID = ev.OriginNode
		}
	}
	return FromPayload(p), nil
}

// ShouldApply reports whether incoming wins over the current DB row.
func (s *Store) ShouldApply(ctx context.Context, incoming ObjectMeta) (bool, error) {
	cur, err := s.GetObject(ctx, incoming.Bucket, incoming.Key)
	if errors.Is(err, ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return Wins(incoming, cur, true), nil
}
