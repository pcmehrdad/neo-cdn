// Package pathutil canonicalizes object keys and applies strip prefixes.
package pathutil

import (
	"fmt"
	"net/url"
	"path"
	"strings"
)

// ErrInvalidKey is returned for traversal or empty keys.
var ErrInvalidKey = fmt.Errorf("invalid object key")

// Canonicalize normalizes an object key:
// decode, reject "..", collapse slashes, trim leading/trailing slashes.
func Canonicalize(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ErrInvalidKey
	}
	// Split and decode each segment to catch encoded ".."
	parts := strings.Split(s, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		dec, err := url.PathUnescape(p)
		if err != nil {
			return "", ErrInvalidKey
		}
		if dec == "." || dec == ".." {
			return "", ErrInvalidKey
		}
		if strings.Contains(dec, "/") || strings.Contains(dec, "\\") {
			return "", ErrInvalidKey
		}
		out = append(out, dec)
	}
	if len(out) == 0 {
		return "", ErrInvalidKey
	}
	return strings.Join(out, "/"), nil
}

// StripPrefixes removes the first matching configured prefix from key.
// Prefixes should already be normalized (no leading slash, trailing slash).
func StripPrefixes(key string, prefixes []string) string {
	for _, p := range prefixes {
		if p == "" {
			continue
		}
		if strings.HasPrefix(key, p) {
			return strings.TrimPrefix(key, p)
		}
	}
	return key
}

// NormalizeIncoming applies strip prefixes then canonicalize.
func NormalizeIncoming(raw string, stripPrefixes []string) (string, error) {
	// First collapse obvious leading slashes for strip match
	s := strings.TrimLeft(raw, "/")
	s = StripPrefixes(s, stripPrefixes)
	return Canonicalize(s)
}

// IsReservedBucket rejects internal directory names.
func IsReservedBucket(name string) bool {
	switch name {
	case "", ".", "..", ".neocdn", ".cache":
		return true
	}
	if strings.Contains(name, "/") || strings.Contains(name, "\\") {
		return true
	}
	if strings.HasPrefix(name, ".") {
		return true
	}
	return false
}

// CleanBucket validates a bucket name (basic S3-ish rules for v1).
func CleanBucket(name string) (string, error) {
	name = strings.TrimSpace(name)
	if IsReservedBucket(name) {
		return "", fmt.Errorf("%w: reserved bucket", ErrInvalidKey)
	}
	if len(name) < 3 || len(name) > 63 {
		return "", fmt.Errorf("%w: bad bucket length", ErrInvalidKey)
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.'
		if !ok {
			return "", fmt.Errorf("%w: bad bucket charset", ErrInvalidKey)
		}
	}
	return name, nil
}

// JoinKey is a path.Join that always uses forward slashes in the logical key.
func JoinKey(parts ...string) string {
	return path.Join(parts...)
}
