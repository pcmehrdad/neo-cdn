package s3_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/cache"
	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/object"
	"github.com/pcmehrdad/neo-cdn/internal/s3"
	"github.com/pcmehrdad/neo-cdn/internal/storage"
)

func TestS3PutGetListDelete(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig(dir)
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-1")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	blobs, err := storage.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := object.New(cfg, blobs, store, cache.New(dir), slog.Default())
	if err := svc.EnsureDefaultBucket(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := s3.New(cfg, slog.Default(), store, svc, nil, nil)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	body := []byte("hello neocdn")
	putReq, err := http.NewRequest(http.MethodPut, srv.URL+"/mybucket/2024/a.txt", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	putReq.Header.Set("Content-Type", "text/plain")
	signV4(putReq, body, "dev-access", "dev-secret-change-me", "us-east-1")
	resp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("put status %d: %s", resp.StatusCode, b)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("missing etag")
	}

	getReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/mybucket/2024/a.txt", nil)
	signV4(getReq, nil, "dev-access", "dev-secret-change-me", "us-east-1")
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	got, _ := io.ReadAll(getResp.Body)
	if getResp.StatusCode != 200 || !bytes.Equal(got, body) {
		t.Fatalf("get status=%d body=%q", getResp.StatusCode, got)
	}

	// strip prefix path
	put2, _ := http.NewRequest(http.MethodPut, srv.URL+"/mybucket/wp-content/uploads/2024/b.txt", bytes.NewReader([]byte("x")))
	signV4(put2, []byte("x"), "dev-access", "dev-secret-change-me", "us-east-1")
	resp2, err := http.DefaultClient.Do(put2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Fatalf("put2 %d", resp2.StatusCode)
	}
	// stored as 2024/b.txt
	get2, _ := http.NewRequest(http.MethodGet, srv.URL+"/mybucket/2024/b.txt", nil)
	signV4(get2, nil, "dev-access", "dev-secret-change-me", "us-east-1")
	r2, err := http.DefaultClient.Do(get2)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != 200 {
		t.Fatalf("get stripped key %d", r2.StatusCode)
	}

	listReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/mybucket?list-type=2&prefix=2024/", nil)
	signV4(listReq, nil, "dev-access", "dev-secret-change-me", "us-east-1")
	listResp, err := http.DefaultClient.Do(listReq)
	if err != nil {
		t.Fatal(err)
	}
	lb, _ := io.ReadAll(listResp.Body)
	listResp.Body.Close()
	if listResp.StatusCode != 200 || !bytes.Contains(lb, []byte("2024/a.txt")) {
		t.Fatalf("list: %s", lb)
	}

	delReq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/mybucket/2024/a.txt", nil)
	signV4(delReq, nil, "dev-access", "dev-secret-change-me", "us-east-1")
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != 204 {
		t.Fatalf("delete %d", delResp.StatusCode)
	}
}

func testConfig(dataDir string) *config.Config {
	return &config.Config{
		Node: config.NodeConfig{ID: "node-1", Name: "t"},
		Server: config.ServerConfig{
			APIPort: "4101", ServePort: "4102", SyncPort: "4103",
			ShutdownTimeout: time.Second, MaxUploadSize: 1 << 20,
		},
		Storage: config.StorageConfig{DataDir: dataDir},
		S3: config.S3Config{
			Region:        "us-east-1",
			DefaultBucket: "mybucket",
			StripPrefixes: []string{"wp-content/uploads/"},
			Credentials:   []config.S3Credential{{AccessKey: "dev-access", SecretKey: "dev-secret-change-me"}},
		},
		Log: config.LogConfig{Level: "error", Format: "text"},
	}
}

func signV4(r *http.Request, payload []byte, access, secret, region string) {
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	datestamp := now.Format("20060102")
	payloadHash := "UNSIGNED-PAYLOAD"
	if payload != nil {
		sum := sha256.Sum256(payload)
		payloadHash = hex.EncodeToString(sum[:])
	}
	r.Header.Set("X-Amz-Date", amzDate)
	r.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if r.Header.Get("Host") == "" {
		r.Header.Set("Host", r.URL.Host)
	}

	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n",
		r.URL.Host, payloadHash, amzDate)
	canonicalURI := r.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalQS := canonicalQuery(r.URL.Query())
	canonicalRequest := strings.Join([]string{
		r.Method, canonicalURI, canonicalQS, canonicalHeaders, signedHeaders, payloadHash,
	}, "\n")
	crHash := sha256Hex([]byte(canonicalRequest))
	scope := datestamp + "/" + region + "/s3/aws4_request"
	sts := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, crHash}, "\n")
	sig := hex.EncodeToString(hmacSHA256(derive(secret, datestamp, region, "s3"), []byte(sts)))
	r.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		access, scope, signedHeaders, sig,
	))
}

func canonicalQuery(q map[string][]string) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, urlEncode(k)+"="+urlEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

func urlEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func derive(secret, date, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(date))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte("aws4_request"))
}

func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write(data)
	return m.Sum(nil)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestS3BucketScopedCreds(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig(dir)
	cfg.S3.Credentials = []config.S3Credential{
		{AccessKey: "admin", SecretKey: "admin-secret"},
		{AccessKey: "tenant-a", SecretKey: "secret-a", Buckets: []string{"bucket-a"}},
		{AccessKey: "tenant-b", SecretKey: "secret-b", Buckets: []string{"bucket-b"}},
	}
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-1")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	blobs, _ := storage.NewFSStore(dir)
	svc := object.New(cfg, blobs, store, cache.New(dir), slog.Default())
	_ = svc.EnsureDefaultBucket(t.Context())
	_ = svc.CreateBucket(t.Context(), "bucket-a")
	_ = svc.CreateBucket(t.Context(), "bucket-b")
	h := s3.New(cfg, slog.Default(), store, svc, nil, nil)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	put := func(access, secret, bucket, key string) int {
		body := []byte("x")
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/"+bucket+"/"+key, bytes.NewReader(body))
		signV4(req, body, access, secret, "us-east-1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	if code := put("tenant-a", "secret-a", "bucket-a", "ok.txt"); code != 200 {
		t.Fatalf("tenant-a → bucket-a want 200 got %d", code)
	}
	if code := put("tenant-a", "secret-a", "bucket-b", "nope.txt"); code != 403 {
		t.Fatalf("tenant-a → bucket-b want 403 got %d", code)
	}
	if code := put("tenant-b", "secret-b", "bucket-b", "ok.txt"); code != 200 {
		t.Fatalf("tenant-b → bucket-b want 200 got %d", code)
	}
	if code := put("admin", "admin-secret", "bucket-a", "admin.txt"); code != 200 {
		t.Fatalf("admin → bucket-a want 200 got %d", code)
	}

	listReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	signV4(listReq, nil, "tenant-a", "secret-a", "us-east-1")
	listResp, err := http.DefaultClient.Do(listReq)
	if err != nil {
		t.Fatal(err)
	}
	lb, _ := io.ReadAll(listResp.Body)
	listResp.Body.Close()
	if listResp.StatusCode != 200 {
		t.Fatalf("list %d %s", listResp.StatusCode, lb)
	}
	if !bytes.Contains(lb, []byte("bucket-a")) || bytes.Contains(lb, []byte("bucket-b")) {
		t.Fatalf("scoped ListBuckets should only show bucket-a: %s", lb)
	}
}

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}
