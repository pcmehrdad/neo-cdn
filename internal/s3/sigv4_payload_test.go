package s3_test

import (
	"bytes"
	"io"
	"net/http"
	"testing"
)

// The signature commits to a payload digest via x-amz-content-sha256. If the
// server does not hash what actually arrives, that commitment is worthless and
// anyone able to modify the request in flight can substitute the body.
func TestUploadRejectsBodyThatDoesNotMatchSignedDigest(t *testing.T) {
	srv := testServer(t)

	honest := []byte("the file the client actually signed")
	tampered := []byte("ATTACKER CONTROLLED CONTENT -- never signed by anyone")

	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/mybucket/victim.txt", bytes.NewReader(honest))
	signV4(req, honest, "dev-access", "dev-secret-change-me", "us-east-1")
	// Swap the body, leaving the signature and headers untouched.
	req.Body = io.NopCloser(bytes.NewReader(tampered))
	req.ContentLength = int64(len(tampered))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("tampered upload accepted with %d: %s", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte("XAmzContentSHA256Mismatch")) {
		t.Errorf("expected XAmzContentSHA256Mismatch, got: %s", body)
	}

	// And nothing may have been stored.
	get, _ := http.NewRequest(http.MethodGet, srv.URL+"/mybucket/victim.txt", nil)
	signV4(get, nil, "dev-access", "dev-secret-change-me", "us-east-1")
	gr, err := http.DefaultClient.Do(get)
	if err != nil {
		t.Fatal(err)
	}
	gr.Body.Close()
	if gr.StatusCode != http.StatusNotFound {
		t.Errorf("object exists after rejected upload: %d", gr.StatusCode)
	}
}

// A correctly signed upload must still succeed unchanged.
func TestUploadAcceptsMatchingDigest(t *testing.T) {
	srv := testServer(t)
	payload := []byte("well-formed payload")

	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/mybucket/ok.txt", bytes.NewReader(payload))
	signV4(req, payload, "dev-access", "dev-secret-change-me", "us-east-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("legitimate upload rejected: %d", resp.StatusCode)
	}
}
