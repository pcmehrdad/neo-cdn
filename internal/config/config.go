// Package config loads NeoCDN node settings from YAML with defaults for omitted keys.
package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
	"gopkg.in/yaml.v3"
)

// Config is the resolved runtime configuration for a NeoCDN node.
type Config struct {
	Node       NodeConfig       `yaml:"node"`
	Server     ServerConfig     `yaml:"server"`
	Storage    StorageConfig    `yaml:"storage"`
	Metadata   MetadataConfig   `yaml:"metadata"`
	S3         S3Config         `yaml:"s3"`
	Routes     []RouteConfig    `yaml:"routes"`
	Transforms TransformsConfig `yaml:"transforms"`
	Caching    CachingConfig    `yaml:"caching"`
	Cluster    ClusterConfig    `yaml:"cluster"`
	Ops        OpsConfig        `yaml:"ops"`
	RateLimit  RateLimitConfig  `yaml:"rate_limit"`
	Log        LogConfig        `yaml:"log"`
}

type NodeConfig struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
}

type ServerConfig struct {
	APIPort         string        `yaml:"api_port"`
	ServePort       string        `yaml:"serve_port"`
	SyncPort        string        `yaml:"sync_port"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	MaxUploadSize   int64         `yaml:"max_upload_size"`
	TrustedProxies  []string      `yaml:"trusted_proxies"`
	// ReadHeaderTimeout bounds how long a client may take to send request
	// headers. Without it a handful of trickled connections can pin every
	// listener open indefinitely (Slowloris).
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"`
	// ReadTimeout/WriteTimeout cover the whole request/response including the
	// body. Zero (the default) leaves them off: a CDN streams multi-gigabyte
	// uploads and downloads, and a wall-clock cap would kill slow but legitimate
	// transfers. Set them if every object you serve is small.
	ReadTimeout    time.Duration `yaml:"read_timeout"`
	WriteTimeout   time.Duration `yaml:"write_timeout"`
	MaxHeaderBytes int           `yaml:"max_header_bytes"`
}

type StorageConfig struct {
	DataDir string `yaml:"data_dir"`
	// FsyncDirs fsyncs the parent directory after atomic blob rename so the
	// directory entry survives power loss. nil / omitted defaults to true.
	FsyncDirs *bool `yaml:"fsync_dirs"`
}

// WantFsyncDirs reports whether parent-dir fsync after rename is enabled (default true).
func (s StorageConfig) WantFsyncDirs() bool {
	if s.FsyncDirs == nil {
		return true
	}
	return *s.FsyncDirs
}

type MetadataConfig struct {
	DBPath string `yaml:"db_path"` // empty → <data_dir>/.neocdn/meta.db
}

type S3Config struct {
	Region        string         `yaml:"region"`
	DefaultBucket string         `yaml:"default_bucket"`
	StripPrefixes []string       `yaml:"strip_prefixes"`
	Credentials   []S3Credential `yaml:"credentials"`
}

// S3Credential is a SigV4 access key. Optional Buckets scopes the key to those
// buckets only; empty/omitted means unrestricted (admin/devops).
type S3Credential struct {
	AccessKey string   `yaml:"access_key"`
	SecretKey string   `yaml:"secret_key"`
	Buckets   []string `yaml:"buckets"` // empty = all buckets
}

type RouteConfig struct {
	Host     string `yaml:"host"`
	BasePath string `yaml:"base_path"`
	Bucket   string `yaml:"bucket"`
}

type TransformsConfig struct {
	Enabled            bool     `yaml:"enabled"`
	MaxWidth           int      `yaml:"max_width"`
	MaxHeight          int      `yaml:"max_height"`
	MaxPixels          int      `yaml:"max_pixels"`
	QualityMin         int      `yaml:"quality_min"`
	QualityMax         int      `yaml:"quality_max"`
	AllowUpscale       bool     `yaml:"allow_upscale"`
	AllowedFit         []string `yaml:"allowed_fit"`
	AllowedSourceTypes []string `yaml:"allowed_source_types"`
}

type CachingConfig struct {
	OriginalsMaxAgeSeconds   int  `yaml:"originals_max_age_seconds"`
	DerivativesMaxAgeSeconds int  `yaml:"derivatives_max_age_seconds"`
	SendImmutable            bool `yaml:"send_immutable"`
}

type ClusterConfig struct {
	// Enabled turns multi-master sync on. false = standalone (no sync listener / pull / push).
	Enabled      *bool         `yaml:"enabled"`
	SyncPSK      string        `yaml:"sync_psk"`
	AdvertiseURL string        `yaml:"advertise_url"` // this node's sync base URL for peer blob fetch (push)
	PullInterval time.Duration `yaml:"pull_interval"` // periodic reconcile; default 30s
	Peers        []PeerConfig  `yaml:"peers"`
}

// IsEnabled reports whether cluster sync is active.
// Default: enabled when peers are configured; otherwise standalone.
func (c ClusterConfig) IsEnabled() bool {
	if c.Enabled != nil {
		return *c.Enabled
	}
	return len(c.Peers) > 0
}

type PeerConfig struct {
	ID      string `yaml:"id"`
	SyncURL string `yaml:"sync_url"` // e.g. http://10.0.0.2:4103
}

// OpsConfig gates localhost operator endpoints (fs-resync, sync-status).
type OpsConfig struct {
	// Token required in X-NeoCDN-Ops-Token (or Authorization: Bearer) for /ops/*.
	// Empty allows localhost-only in development (logged as warning at startup).
	Token string `yaml:"token"`
}

// UnmarshalYAML parses pull_interval as a duration string.
func (c *ClusterConfig) UnmarshalYAML(node *yaml.Node) error {
	var raw struct {
		Enabled      *bool        `yaml:"enabled"`
		SyncPSK      string       `yaml:"sync_psk"`
		AdvertiseURL string       `yaml:"advertise_url"`
		PullInterval string       `yaml:"pull_interval"`
		Peers        []PeerConfig `yaml:"peers"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}
	c.Enabled = raw.Enabled
	c.SyncPSK = strings.TrimSpace(raw.SyncPSK)
	c.AdvertiseURL = strings.TrimRight(strings.TrimSpace(raw.AdvertiseURL), "/")
	c.Peers = raw.Peers
	if raw.PullInterval != "" {
		d, err := time.ParseDuration(raw.PullInterval)
		if err != nil {
			return fmt.Errorf("cluster.pull_interval: %w", err)
		}
		c.PullInterval = d
	}
	return nil
}

type RateLimitConfig struct {
	ServeRPSPerIP         float64 `yaml:"serve_rps_per_ip"`
	TransformMissRPSPerIP float64 `yaml:"transform_miss_rps_per_ip"`
}

type LogConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// UnmarshalYAML parses shutdown_timeout as a duration string.
func (s *ServerConfig) UnmarshalYAML(node *yaml.Node) error {
	var raw struct {
		APIPort           string   `yaml:"api_port"`
		ServePort         string   `yaml:"serve_port"`
		SyncPort          string   `yaml:"sync_port"`
		ShutdownTimeout   string   `yaml:"shutdown_timeout"`
		MaxUploadSize     int64    `yaml:"max_upload_size"`
		TrustedProxies    []string `yaml:"trusted_proxies"`
		ReadHeaderTimeout string   `yaml:"read_header_timeout"`
		ReadTimeout       string   `yaml:"read_timeout"`
		WriteTimeout      string   `yaml:"write_timeout"`
		MaxHeaderBytes    int      `yaml:"max_header_bytes"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}
	// Assign only what the YAML actually set, so a partial `server:` block keeps
	// the defaults for everything it omits. Overwriting unconditionally would
	// silently zero out read_header_timeout and reopen the Slowloris hole.
	setStr(&s.APIPort, raw.APIPort)
	setStr(&s.ServePort, raw.ServePort)
	setStr(&s.SyncPort, raw.SyncPort)
	if raw.MaxUploadSize != 0 {
		s.MaxUploadSize = raw.MaxUploadSize
	}
	if raw.MaxHeaderBytes != 0 {
		s.MaxHeaderBytes = raw.MaxHeaderBytes
	}
	if raw.TrustedProxies != nil {
		s.TrustedProxies = raw.TrustedProxies
	}
	for _, d := range []struct {
		name string
		raw  string
		dst  *time.Duration
	}{
		{"shutdown_timeout", raw.ShutdownTimeout, &s.ShutdownTimeout},
		{"read_header_timeout", raw.ReadHeaderTimeout, &s.ReadHeaderTimeout},
		{"read_timeout", raw.ReadTimeout, &s.ReadTimeout},
		{"write_timeout", raw.WriteTimeout, &s.WriteTimeout},
	} {
		if d.raw == "" {
			continue
		}
		parsed, err := time.ParseDuration(d.raw)
		if err != nil {
			return fmt.Errorf("server.%s: %w", d.name, err)
		}
		*d.dst = parsed
	}
	return nil
}

// Load reads and validates a YAML config file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	cfg := defaults()
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}
	cfg.applyDerived()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func defaults() *Config {
	return &Config{
		Node: NodeConfig{ID: "node-1", Name: "neocdn-1"},
		Server: ServerConfig{
			APIPort:           "4101",
			ServePort:         "4102",
			SyncPort:          "4103",
			ShutdownTimeout:   15 * time.Second,
			MaxUploadSize:     5 << 30,
			ReadHeaderTimeout: 10 * time.Second,
			MaxHeaderBytes:    1 << 20,
		},
		Storage: StorageConfig{DataDir: "./data"},
		S3: S3Config{
			Region:        "us-east-1",
			DefaultBucket: "mybucket",
		},
		Transforms: TransformsConfig{
			Enabled:            true,
			MaxWidth:           4096,
			MaxHeight:          4096,
			MaxPixels:          20_000_000,
			QualityMin:         40,
			QualityMax:         90,
			AllowedFit:         []string{"cover", "contain", "inside"},
			AllowedSourceTypes: []string{"image/jpeg", "image/png", "image/webp", "image/gif"},
		},
		Caching: CachingConfig{
			OriginalsMaxAgeSeconds:   31536000,
			DerivativesMaxAgeSeconds: 31536000,
			SendImmutable:            false,
		},
		RateLimit: RateLimitConfig{
			ServeRPSPerIP:         60,
			TransformMissRPSPerIP: 5,
		},
		Cluster: ClusterConfig{
			PullInterval: 30 * time.Second,
		},
		Log: LogConfig{Level: "info", Format: "text"},
	}
}

func (c *Config) applyDerived() {
	c.Storage.DataDir = filepath.Clean(c.Storage.DataDir)
	if c.Metadata.DBPath == "" {
		c.Metadata.DBPath = filepath.Join(c.Storage.DataDir, ".neocdn", "meta.db")
	} else {
		c.Metadata.DBPath = filepath.Clean(c.Metadata.DBPath)
	}
	if c.Cluster.PullInterval <= 0 {
		c.Cluster.PullInterval = 30 * time.Second
	}
	c.Cluster.AdvertiseURL = strings.TrimRight(strings.TrimSpace(c.Cluster.AdvertiseURL), "/")
	c.Cluster.SyncPSK = strings.TrimSpace(c.Cluster.SyncPSK)
	c.Ops.Token = strings.TrimSpace(c.Ops.Token)
	for i := range c.Routes {
		c.Routes[i].Host = strings.ToLower(strings.TrimSpace(c.Routes[i].Host))
		c.Routes[i].BasePath = normalizeBasePath(c.Routes[i].BasePath)
		if c.Routes[i].Bucket == "" {
			c.Routes[i].Bucket = c.S3.DefaultBucket
		}
	}
	for i := range c.S3.StripPrefixes {
		p := strings.TrimSpace(c.S3.StripPrefixes[i])
		p = strings.TrimPrefix(p, "/")
		if p != "" && !strings.HasSuffix(p, "/") {
			p += "/"
		}
		c.S3.StripPrefixes[i] = p
	}
	for i := range c.S3.Credentials {
		c.S3.Credentials[i].AccessKey = strings.TrimSpace(c.S3.Credentials[i].AccessKey)
		c.S3.Credentials[i].SecretKey = strings.TrimSpace(c.S3.Credentials[i].SecretKey)
		seen := map[string]struct{}{}
		var cleaned []string
		for _, b := range c.S3.Credentials[i].Buckets {
			b = strings.TrimSpace(b)
			if b == "" {
				continue
			}
			name, err := pathutil.CleanBucket(b)
			if err != nil {
				// leave as-is; Validate will reject
				cleaned = append(cleaned, b)
				continue
			}
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			cleaned = append(cleaned, name)
		}
		c.S3.Credentials[i].Buckets = cleaned
	}
}

// setStr assigns v to dst only when v is non-empty, preserving defaults.
func setStr(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

func normalizeBasePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	// collapse duplicate slashes
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	return p
}

// Validate checks required fields and basic sanity.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Node.ID) == "" {
		return fmt.Errorf("node.id is required")
	}
	if c.Server.APIPort == "" || c.Server.ServePort == "" {
		return fmt.Errorf("server.api_port and serve_port are required")
	}
	if c.Cluster.IsEnabled() && c.Server.SyncPort == "" {
		return fmt.Errorf("server.sync_port is required when cluster is enabled")
	}
	if c.Server.MaxUploadSize <= 0 {
		return fmt.Errorf("server.max_upload_size must be positive")
	}
	if c.Server.ShutdownTimeout <= 0 {
		return fmt.Errorf("server.shutdown_timeout must be positive")
	}
	if c.Storage.DataDir == "" {
		return fmt.Errorf("storage.data_dir is required")
	}
	if c.S3.DefaultBucket == "" {
		return fmt.Errorf("s3.default_bucket is required")
	}
	// Reject at startup rather than letting every request fail: an unusable
	// bucket name (uppercase, too short, reserved) passes through config and
	// only surfaces as a 400 on the serve port.
	if _, err := pathutil.CleanBucket(c.S3.DefaultBucket); err != nil {
		return fmt.Errorf("s3.default_bucket %q: %w", c.S3.DefaultBucket, err)
	}
	if c.S3.Region == "" {
		return fmt.Errorf("s3.region is required")
	}
	seenAK := map[string]struct{}{}
	for i, cred := range c.S3.Credentials {
		if cred.AccessKey == "" || cred.SecretKey == "" {
			return fmt.Errorf("s3.credentials[%d]: access_key and secret_key are required", i)
		}
		if _, dup := seenAK[cred.AccessKey]; dup {
			return fmt.Errorf("s3.credentials[%d]: duplicate access_key %q", i, cred.AccessKey)
		}
		seenAK[cred.AccessKey] = struct{}{}
		for j, b := range cred.Buckets {
			if _, err := pathutil.CleanBucket(b); err != nil {
				return fmt.Errorf("s3.credentials[%d].buckets[%d]: %w", i, j, err)
			}
		}
	}
	for i, r := range c.Routes {
		if r.Host == "" {
			return fmt.Errorf("routes[%d].host is required", i)
		}
		if r.BasePath == "" || !strings.HasPrefix(r.BasePath, "/") || !strings.HasSuffix(r.BasePath, "/") {
			return fmt.Errorf("routes[%d].base_path must be absolute and end with /", i)
		}
		if r.Bucket == "" {
			return fmt.Errorf("routes[%d].bucket is required", i)
		}
		if _, err := pathutil.CleanBucket(r.Bucket); err != nil {
			return fmt.Errorf("routes[%d].bucket %q: %w", i, r.Bucket, err)
		}
	}
	for i, cidr := range c.Server.TrustedProxies {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("server.trusted_proxies[%d]: %w", i, err)
		}
	}
	if c.Caching.SendImmutable {
		return fmt.Errorf("caching.send_immutable must be false (overwritable originals)")
	}
	switch strings.ToLower(c.Log.Level) {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log.level must be debug|info|warn|error")
	}
	switch strings.ToLower(c.Log.Format) {
	case "text", "json":
	default:
		return fmt.Errorf("log.format must be text|json")
	}
	if c.Cluster.IsEnabled() {
		if c.Cluster.SyncPSK == "" {
			return fmt.Errorf("cluster.sync_psk is required when cluster is enabled")
		}
		if len(c.Cluster.Peers) == 0 {
			return fmt.Errorf("cluster.peers is required when cluster is enabled (or set cluster.enabled: false for standalone)")
		}
		if c.Cluster.AdvertiseURL == "" {
			return fmt.Errorf("cluster.advertise_url is required when cluster is enabled (peers fetch blobs from it)")
		}
		for i, p := range c.Cluster.Peers {
			if p.ID == "" || p.SyncURL == "" {
				return fmt.Errorf("cluster.peers[%d]: id and sync_url are required", i)
			}
		}
	}
	return nil
}

// EnsureDataDirs creates data_dir, .neocdn, and .cache.
func (c *Config) EnsureDataDirs() error {
	dirs := []string{
		c.Storage.DataDir,
		filepath.Join(c.Storage.DataDir, ".neocdn"),
		filepath.Join(c.Storage.DataDir, ".cache"),
		filepath.Dir(c.Metadata.DBPath),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %q: %w", d, err)
		}
	}
	return nil
}
