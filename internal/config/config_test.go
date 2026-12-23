package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/config"
)

func TestLoadDefaultConfigFile(t *testing.T) {
	cfg, err := config.Load("../../configs/config.yaml")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Node.ID != "node-1" {
		t.Fatalf("node.id=%q", cfg.Node.ID)
	}
	if cfg.Server.APIPort != "4101" || cfg.Server.ServePort != "4102" || cfg.Server.SyncPort != "4103" {
		t.Fatalf("ports api=%s serve=%s sync=%s", cfg.Server.APIPort, cfg.Server.ServePort, cfg.Server.SyncPort)
	}
	if cfg.Metadata.DBPath == "" {
		t.Fatal("expected derived db_path")
	}
	if len(cfg.Routes) < 1 {
		t.Fatal("expected routes")
	}
	if cfg.Routes[0].BasePath != "/myfiles/" {
		t.Fatalf("base_path=%q", cfg.Routes[0].BasePath)
	}
	if len(cfg.S3.Credentials) != 1 || cfg.S3.Credentials[0].AccessKey != "dev-access" {
		t.Fatalf("credentials=%+v", cfg.S3.Credentials)
	}
	if !cfg.Storage.WantFsyncDirs() {
		t.Fatal("fsync_dirs should default to true when omitted")
	}
}

func TestValidateRejectsImmutable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.yaml")
	content := `
node: { id: "n1", name: "n" }
server:
  api_port: "1"
  serve_port: "2"
  sync_port: "3"
  shutdown_timeout: "1s"
  max_upload_size: 100
storage: { data_dir: "./data" }
s3:
  region: us-east-1
  default_bucket: mybucket
  credentials: [{ access_key: a, secret_key: b }]
caching:
  send_immutable: true
log: { level: info, format: text }
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := config.Load(path)
	if err == nil {
		t.Fatal("expected error for send_immutable")
	}
}

func TestEnsureDataDirs(t *testing.T) {
	cfg := mustMinimal(t)
	cfg.Storage.DataDir = t.TempDir()
	cfg.Metadata.DBPath = filepath.Join(cfg.Storage.DataDir, ".neocdn", "meta.db")
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".neocdn", ".cache"} {
		p := filepath.Join(cfg.Storage.DataDir, rel)
		st, err := os.Stat(p)
		if err != nil || !st.IsDir() {
			t.Fatalf("%s: %v", rel, err)
		}
	}
}

func mustMinimal(t *testing.T) *config.Config {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "ok.yaml")
	content := `
node: { id: "n1", name: "n" }
server:
  api_port: "4101"
  serve_port: "4102"
  sync_port: "4103"
  shutdown_timeout: "15s"
  max_upload_size: 1000
storage: { data_dir: "./data" }
s3:
  region: us-east-1
  default_bucket: mybucket
  credentials: [{ access_key: a, secret_key: b }]
log: { level: info, format: text }
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
