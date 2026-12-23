// Package keylock provides per-key mutual exclusion.
//
// Object writes touch two stores that must agree: the blob on disk and the row
// in SQLite. A local PUT and an inbound sync event for the same key can
// otherwise interleave between those two writes and leave the ETag in the
// database describing bytes that are no longer on disk.
package keylock

import "sync"

// Locker hands out one mutex per key. Entries are reference-counted and
// dropped once the last holder releases, so the map stays proportional to
// in-flight writes rather than to the number of objects ever written.
type Locker struct {
	mu sync.Mutex
	m  map[string]*entry
}

type entry struct {
	mu   sync.Mutex
	refs int
}

// New builds an empty Locker.
func New() *Locker {
	return &Locker{m: make(map[string]*entry)}
}

// Lock acquires the mutex for key and returns the release function.
// Callers should `defer unlock()` immediately.
func (l *Locker) Lock(key string) (unlock func()) {
	l.mu.Lock()
	if l.m == nil {
		l.m = make(map[string]*entry)
	}
	e, ok := l.m[key]
	if !ok {
		e = &entry{}
		l.m[key] = e
	}
	e.refs++
	l.mu.Unlock()

	e.mu.Lock()

	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Unlock()
			l.mu.Lock()
			e.refs--
			if e.refs == 0 {
				delete(l.m, key)
			}
			l.mu.Unlock()
		})
	}
}

// ObjectKey builds the lock key for a bucket/object pair.
func ObjectKey(bucket, key string) string {
	return bucket + "\x00" + key
}
