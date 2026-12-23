package s3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/config"
)

const (
	algorithm       = "AWS4-HMAC-SHA256"
	unsignedPayload = "UNSIGNED-PAYLOAD"
)

// CredentialsProvider looks up secret by access key.
type CredentialsProvider interface {
	Secret(accessKey string) (secret string, ok bool)
}

// BucketAuthorizer reports whether an access key may use a bucket.
type BucketAuthorizer interface {
	AllowsBucket(accessKey, bucket string) bool
	// AllowedBuckets returns the allow-list (nil = unrestricted).
	AllowedBuckets(accessKey string) (buckets []string, unrestricted bool)
}

// CredEntry is one configured access key.
type CredEntry struct {
	Secret  string
	Buckets map[string]struct{} // nil or empty map with unrestricted=true → all buckets
	All     bool                // true when buckets list was empty in config
}

// CredStore is access_key → secret + optional bucket scope.
type CredStore map[string]CredEntry

// NewCredStore builds a store from config credentials.
func NewCredStore(list []config.S3Credential) CredStore {
	out := CredStore{}
	for _, c := range list {
		e := CredEntry{Secret: c.SecretKey, All: len(c.Buckets) == 0}
		if !e.All {
			e.Buckets = make(map[string]struct{}, len(c.Buckets))
			for _, b := range c.Buckets {
				e.Buckets[b] = struct{}{}
			}
		}
		out[c.AccessKey] = e
	}
	return out
}

func (m CredStore) Secret(accessKey string) (string, bool) {
	e, ok := m[accessKey]
	if !ok {
		return "", false
	}
	return e.Secret, true
}

func (m CredStore) AllowsBucket(accessKey, bucket string) bool {
	e, ok := m[accessKey]
	if !ok {
		return false
	}
	if e.All {
		return true
	}
	_, ok = e.Buckets[bucket]
	return ok
}

func (m CredStore) AllowedBuckets(accessKey string) ([]string, bool) {
	e, ok := m[accessKey]
	if !ok {
		return nil, false
	}
	if e.All {
		return nil, true
	}
	out := make([]string, 0, len(e.Buckets))
	for b := range e.Buckets {
		out = append(out, b)
	}
	sort.Strings(out)
	return out, false
}

// MapCreds is a simple access_key → secret map (unrestricted). Kept for tests.
type MapCreds map[string]string

func (m MapCreds) Secret(accessKey string) (string, bool) {
	s, ok := m[accessKey]
	return s, ok
}

func (m MapCreds) AllowsBucket(accessKey, bucket string) bool {
	_, ok := m[accessKey]
	return ok
}

func (m MapCreds) AllowedBuckets(accessKey string) ([]string, bool) {
	if _, ok := m[accessKey]; !ok {
		return nil, false
	}
	return nil, true
}

// AuthResult is produced after successful SigV4 verification.
type AuthResult struct {
	AccessKey string
	Region    string
	Service   string
}

// VerifySigV4 verifies AWS Signature Version 4 on the request.
func VerifySigV4(r *http.Request, region string, creds CredentialsProvider) (*AuthResult, error) {
	auth := r.Header.Get("Authorization")
	if auth == "" {
		return nil, fmt.Errorf("missing Authorization")
	}
	if !strings.HasPrefix(auth, algorithm+" ") {
		return nil, fmt.Errorf("unsupported algorithm")
	}

	parts := parseAuthHeader(auth[len(algorithm)+1:])
	cred := parts["Credential"]
	signedHeaders := parts["SignedHeaders"]
	signature := parts["Signature"]
	if cred == "" || signedHeaders == "" || signature == "" {
		return nil, fmt.Errorf("malformed Authorization")
	}

	credParts := strings.Split(cred, "/")
	if len(credParts) != 5 {
		return nil, fmt.Errorf("malformed credential")
	}
	accessKey, datestamp, credRegion, service, term := credParts[0], credParts[1], credParts[2], credParts[3], credParts[4]
	if term != "aws4_request" {
		return nil, fmt.Errorf("bad credential scope")
	}
	if service != "s3" {
		return nil, fmt.Errorf("unexpected service %q", service)
	}
	if credRegion != region {
		return nil, fmt.Errorf("region mismatch")
	}

	secret, ok := creds.Secret(accessKey)
	if !ok {
		return nil, fmt.Errorf("unknown access key")
	}

	amzDate := r.Header.Get("X-Amz-Date")
	if amzDate == "" {
		return nil, fmt.Errorf("missing x-amz-date")
	}
	t, err := time.Parse("20060102T150405Z", amzDate)
	if err != nil {
		return nil, fmt.Errorf("bad date")
	}
	if d := time.Since(t); d > 15*time.Minute || d < -15*time.Minute {
		return nil, fmt.Errorf("request time skew")
	}
	if t.UTC().Format("20060102") != datestamp {
		return nil, fmt.Errorf("datestamp mismatch")
	}

	payloadHash := r.Header.Get("X-Amz-Content-Sha256")
	if payloadHash == "" {
		payloadHash = unsignedPayload
	}

	canonicalHeaders, signedHeaderNames, err := buildCanonicalHeaders(r, signedHeaders)
	if err != nil {
		return nil, err
	}
	canonicalURI := canonicalURIPath(r.URL)
	canonicalQS := canonicalQueryString(r.URL.Query())

	canonicalRequest := strings.Join([]string{
		r.Method,
		canonicalURI,
		canonicalQS,
		canonicalHeaders,
		signedHeaderNames,
		payloadHash,
	}, "\n")

	crHash := sha256Hex([]byte(canonicalRequest))
	scope := strings.Join([]string{datestamp, credRegion, service, "aws4_request"}, "/")
	stringToSign := strings.Join([]string{
		algorithm,
		amzDate,
		scope,
		crHash,
	}, "\n")

	signingKey := deriveKey(secret, datestamp, credRegion, service)
	expected := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))
	if !hmac.Equal([]byte(strings.ToLower(expected)), []byte(strings.ToLower(signature))) {
		return nil, fmt.Errorf("signature mismatch")
	}

	// The signature only proves the client committed to this digest; it says
	// nothing about the bytes that actually arrived. Bind the two together by
	// hashing the body as the handler streams it. A mismatch surfaces as a read
	// error at EOF, which aborts the write before the temp file is renamed.
	if isVerifiablePayloadHash(payloadHash) {
		r.Body = newVerifyingBody(r.Body, payloadHash)
	}

	return &AuthResult{AccessKey: accessKey, Region: credRegion, Service: service}, nil
}

// ErrPayloadHashMismatch means the body did not hash to the signed digest.
var ErrPayloadHashMismatch = errors.New("payload does not match x-amz-content-sha256")

// isVerifiablePayloadHash reports whether the header holds a literal SHA-256
// we can check. UNSIGNED-PAYLOAD is a deliberate client opt-out, and the
// STREAMING-* variants carry their own per-chunk framing we do not decode.
func isVerifiablePayloadHash(h string) bool {
	if len(h) != 64 {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

// verifyingBody hashes the request body as it is read and fails the final Read
// if the digest does not match what the signature committed to.
type verifyingBody struct {
	inner    io.ReadCloser
	hash     hash.Hash
	expected string
	checked  bool
}

func newVerifyingBody(inner io.ReadCloser, expected string) *verifyingBody {
	if inner == nil {
		inner = http.NoBody
	}
	return &verifyingBody{inner: inner, hash: sha256.New(), expected: strings.ToLower(expected)}
}

func (v *verifyingBody) Read(p []byte) (int, error) {
	n, err := v.inner.Read(p)
	if n > 0 {
		_, _ = v.hash.Write(p[:n])
	}
	if errors.Is(err, io.EOF) && !v.checked {
		v.checked = true
		if got := hex.EncodeToString(v.hash.Sum(nil)); got != v.expected {
			return n, fmt.Errorf("%w: got %s, signed %s", ErrPayloadHashMismatch, got, v.expected)
		}
	}
	return n, err
}

func (v *verifyingBody) Close() error { return v.inner.Close() }

func parseAuthHeader(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		out[k] = strings.Trim(v, `"`)
	}
	return out
}

func buildCanonicalHeaders(r *http.Request, signedHeadersCSV string) (canonical, signedNames string, err error) {
	names := strings.Split(signedHeadersCSV, ";")
	var b strings.Builder
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	normNames := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.ToLower(strings.TrimSpace(name))
		normNames = append(normNames, name)
		var val string
		switch name {
		case "host":
			val = host
		default:
			vals := r.Header.Values(name)
			if len(vals) == 0 {
				vals = r.Header.Values(http.CanonicalHeaderKey(name))
			}
			if len(vals) == 0 {
				return "", "", fmt.Errorf("missing signed header %q", name)
			}
			val = strings.Join(vals, ",")
		}
		val = strings.Join(strings.Fields(val), " ")
		b.WriteString(name)
		b.WriteByte(':')
		b.WriteString(val)
		b.WriteByte('\n')
	}
	return b.String(), strings.Join(normNames, ";"), nil
}

func canonicalURIPath(u *url.URL) string {
	// Prefer RawPath if set (pre-escaped); S3 does not double-encode.
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func canonicalQueryString(q url.Values) string {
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
		ek := uriEncode(k, true)
		for _, v := range vals {
			parts = append(parts, ek+"="+uriEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else if c == '/' && !encodeSlash {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func deriveKey(secret, datestamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(datestamp))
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
