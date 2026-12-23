// Package route matches Host + base_path to a bucket and object key remainder.
package route

import (
	"net"
	"strings"

	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
)

// Match is a successful route resolution.
type Match struct {
	Host     string
	BasePath string
	Bucket   string
	Key      string // canonical object key
}

// Matcher resolves public CDN requests against config routes.
type Matcher struct {
	routes []config.RouteConfig
}

// New builds a matcher from config routes (already normalized by config.Load).
func New(routes []config.RouteConfig) *Matcher {
	return &Matcher{routes: routes}
}

// Resolve finds the best route for host + request path.
// host may include a port (stripped). Longer base_path wins; ties keep declaration order.
func (m *Matcher) Resolve(host, reqPath string) (Match, bool, error) {
	host = stripHostPort(host)
	host = strings.ToLower(strings.TrimSpace(host))
	reqPath = normalizeRequestPath(reqPath)

	var best *config.RouteConfig
	bestLen := -1
	for i := range m.routes {
		r := &m.routes[i]
		if r.Host != host {
			continue
		}
		if !strings.HasPrefix(reqPath, r.BasePath) {
			continue
		}
		if len(r.BasePath) > bestLen {
			best = r
			bestLen = len(r.BasePath)
		}
	}
	if best == nil {
		return Match{}, false, nil
	}

	remainder := strings.TrimPrefix(reqPath, best.BasePath)
	if remainder == "" || remainder == "/" {
		return Match{}, false, pathutil.ErrInvalidKey
	}
	key, err := pathutil.Canonicalize(remainder)
	if err != nil {
		return Match{}, false, err
	}
	return Match{
		Host:     best.Host,
		BasePath: best.BasePath,
		Bucket:   best.Bucket,
		Key:      key,
	}, true, nil
}

func stripHostPort(host string) string {
	// IPv6 in brackets: [::<port>] handled by SplitHostPort
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

func normalizeRequestPath(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	return p
}
