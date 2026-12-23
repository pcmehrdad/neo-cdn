package s3_test

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"testing"
)

// The part manifest decides which staged bytes become the object, so it must be
// covered by the same payload check as any other signed body. Parsing without
// reading to EOF would leave it unverified.
func TestCompleteMultipartRejectsTamperedManifest(t *testing.T) {
	srv := testServer(t)
	objURL := srv.URL + "/mybucket/media/clip.bin"

	code, body := doSigned(t, http.MethodPost, objURL+"?uploads", []byte{})
	if code != http.StatusOK {
		t.Fatalf("initiate: %d %s", code, body)
	}
	var initiated struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(body, &initiated); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2} {
		u := fmt.Sprintf("%s?partNumber=%d&uploadId=%s", objURL, n, initiated.UploadID)
		if code, body := doSigned(t, http.MethodPut, u, bytes.Repeat([]byte("x"), 64)); code != http.StatusOK {
			t.Fatalf("upload part %d: %d %s", n, code, body)
		}
	}

	signedManifest := []byte(`<CompleteMultipartUpload>` +
		`<Part><PartNumber>1</PartNumber><ETag>""</ETag></Part>` +
		`<Part><PartNumber>2</PartNumber><ETag>""</ETag></Part>` +
		`</CompleteMultipartUpload>`)
	// Drop part 2 after signing: a valid-looking manifest the client never signed.
	tampered := []byte(`<CompleteMultipartUpload>` +
		`<Part><PartNumber>1</PartNumber><ETag>""</ETag></Part>` +
		`</CompleteMultipartUpload>`)

	req, _ := http.NewRequest(http.MethodPost, objURL+"?uploadId="+initiated.UploadID,
		bytes.NewReader(signedManifest))
	signV4(req, signedManifest, "dev-access", "dev-secret-change-me", "us-east-1")
	req.Body = io.NopCloser(bytes.NewReader(tampered))
	req.ContentLength = int64(len(tampered))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		t.Fatalf("tampered part manifest accepted: %s", out)
	}
	if !bytes.Contains(out, []byte("XAmzContentSHA256Mismatch")) {
		t.Errorf("expected a payload digest mismatch, got %d: %s", resp.StatusCode, out)
	}
}
