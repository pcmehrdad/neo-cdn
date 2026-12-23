// Package version carries build metadata for the node.
//
// All values are injected at link time, so a binary built from source
// without flags reports "dev":
//
//	go build -ldflags "-X github.com/pcmehrdad/neo-cdn/internal/version.Version=1.0.0 \
//	  -X github.com/pcmehrdad/neo-cdn/internal/version.Commit=abc1234 \
//	  -X github.com/pcmehrdad/neo-cdn/internal/version.BuildDate=2026-12-23T09:00:00Z"
//
// GET /health on every port reports Version; `neo-cdn --version` prints all three.
package version

var (
	// Version is the release version (e.g. "1.0.0") or "dev" for source builds.
	Version = "dev"
	// Commit is the git SHA the binary was built from.
	Commit = "none"
	// BuildDate is the UTC build timestamp (RFC3339) or "unknown".
	BuildDate = "unknown"
)
