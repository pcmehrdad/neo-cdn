package s3_test

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// doSigned signs and performs one request, returning status and body.
func doSigned(t *testing.T, method, url string, body []byte) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	signV4(req, body, "dev-access", "dev-secret-change-me", "us-east-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func TestMultipartUploadRoundTrip(t *testing.T) {
	srv := testServer(t)
	objURL := srv.URL + "/mybucket/videos/big.bin"

	// 1. Initiate
	code, body := doSigned(t, http.MethodPost, objURL+"?uploads", []byte{})
	if code != http.StatusOK {
		t.Fatalf("initiate: %d %s", code, body)
	}
	var initiated struct {
		Bucket   string `xml:"Bucket"`
		Key      string `xml:"Key"`
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(body, &initiated); err != nil {
		t.Fatalf("parse initiate: %v (%s)", err, body)
	}
	if initiated.UploadID == "" {
		t.Fatalf("no upload id: %s", body)
	}
	if initiated.Key != "videos/big.bin" {
		t.Errorf("key = %q, want videos/big.bin", initiated.Key)
	}

	// 2. Upload three parts, deliberately out of order.
	partData := map[int][]byte{
		1: bytes.Repeat([]byte("A"), 5<<10),
		2: bytes.Repeat([]byte("B"), 3<<10),
		3: []byte("tail-of-the-object"),
	}
	etags := map[int]string{}
	for _, n := range []int{2, 1, 3} {
		u := fmt.Sprintf("%s?partNumber=%d&uploadId=%s", objURL, n, initiated.UploadID)
		code, body := doSigned(t, http.MethodPut, u, partData[n])
		if code != http.StatusOK {
			t.Fatalf("upload part %d: %d %s", n, code, body)
		}
		etags[n] = ""
		_ = body
	}

	// 3. ListParts should show all three, ascending.
	code, body = doSigned(t, http.MethodGet, objURL+"?uploadId="+initiated.UploadID, nil)
	if code != http.StatusOK {
		t.Fatalf("list parts: %d %s", code, body)
	}
	var listed struct {
		Parts []struct {
			PartNumber int    `xml:"PartNumber"`
			ETag       string `xml:"ETag"`
			Size       int64  `xml:"Size"`
		} `xml:"Part"`
	}
	if err := xml.Unmarshal(body, &listed); err != nil {
		t.Fatalf("parse list parts: %v (%s)", err, body)
	}
	if len(listed.Parts) != 3 {
		t.Fatalf("listed %d parts, want 3: %s", len(listed.Parts), body)
	}
	for i, p := range listed.Parts {
		if p.PartNumber != i+1 {
			t.Errorf("part %d out of order: got %d", i, p.PartNumber)
		}
		if want := int64(len(partData[p.PartNumber])); p.Size != want {
			t.Errorf("part %d size = %d, want %d", p.PartNumber, p.Size, want)
		}
		etags[p.PartNumber] = strings.Trim(p.ETag, `"`)
	}

	// 4. Complete, echoing the ETags the server reported.
	var manifest strings.Builder
	manifest.WriteString("<CompleteMultipartUpload>")
	for n := 1; n <= 3; n++ {
		fmt.Fprintf(&manifest, "<Part><PartNumber>%d</PartNumber><ETag>%q</ETag></Part>", n, etags[n])
	}
	manifest.WriteString("</CompleteMultipartUpload>")
	code, body = doSigned(t, http.MethodPost, objURL+"?uploadId="+initiated.UploadID, []byte(manifest.String()))
	if code != http.StatusOK {
		t.Fatalf("complete: %d %s", code, body)
	}

	// 5. The object must read back as the parts concatenated in order.
	code, got := doSigned(t, http.MethodGet, objURL, nil)
	if code != http.StatusOK {
		t.Fatalf("get object: %d %s", code, got)
	}
	want := append(append(append([]byte{}, partData[1]...), partData[2]...), partData[3]...)
	if !bytes.Equal(got, want) {
		t.Fatalf("assembled object mismatch: got %d bytes, want %d", len(got), len(want))
	}

	// 6. The upload is finished, so its id must no longer resolve.
	code, _ = doSigned(t, http.MethodGet, objURL+"?uploadId="+initiated.UploadID, nil)
	if code != http.StatusNotFound {
		t.Errorf("list parts after complete = %d, want 404", code)
	}
}

func TestMultipartAbortDiscardsParts(t *testing.T) {
	srv := testServer(t)
	objURL := srv.URL + "/mybucket/tmp/aborted.bin"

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

	u := fmt.Sprintf("%s?partNumber=1&uploadId=%s", objURL, initiated.UploadID)
	if code, body := doSigned(t, http.MethodPut, u, []byte("some data")); code != http.StatusOK {
		t.Fatalf("upload part: %d %s", code, body)
	}

	code, body = doSigned(t, http.MethodDelete, objURL+"?uploadId="+initiated.UploadID, nil)
	if code != http.StatusNoContent {
		t.Fatalf("abort: %d %s", code, body)
	}
	// Aborting must not publish an object.
	if code, _ := doSigned(t, http.MethodGet, objURL, nil); code != http.StatusNotFound {
		t.Errorf("object exists after abort: %d", code)
	}
	if code, _ := doSigned(t, http.MethodGet, objURL+"?uploadId="+initiated.UploadID, nil); code != http.StatusNotFound {
		t.Errorf("upload still listable after abort: %d", code)
	}
}

func TestMultipartRejectsUnknownPart(t *testing.T) {
	srv := testServer(t)
	objURL := srv.URL + "/mybucket/tmp/gappy.bin"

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
	u := fmt.Sprintf("%s?partNumber=1&uploadId=%s", objURL, initiated.UploadID)
	if code, body := doSigned(t, http.MethodPut, u, []byte("only part one")); code != http.StatusOK {
		t.Fatalf("upload part: %d %s", code, body)
	}

	// Claim a part 2 that was never uploaded: completing must fail, not
	// silently produce a truncated object.
	manifest := `<CompleteMultipartUpload>` +
		`<Part><PartNumber>1</PartNumber><ETag>""</ETag></Part>` +
		`<Part><PartNumber>2</PartNumber><ETag>""</ETag></Part>` +
		`</CompleteMultipartUpload>`
	code, body = doSigned(t, http.MethodPost, objURL+"?uploadId="+initiated.UploadID, []byte(manifest))
	if code != http.StatusBadRequest {
		t.Fatalf("complete with missing part = %d, want 400: %s", code, body)
	}
	if !bytes.Contains(body, []byte("InvalidPart")) {
		t.Errorf("expected InvalidPart error, got: %s", body)
	}
	if code, _ := doSigned(t, http.MethodGet, objURL, nil); code != http.StatusNotFound {
		t.Errorf("object published despite failed complete: %d", code)
	}
}

func TestMultipartUploadIDIsScopedToKey(t *testing.T) {
	srv := testServer(t)
	code, body := doSigned(t, http.MethodPost, srv.URL+"/mybucket/a/one.bin?uploads", []byte{})
	if code != http.StatusOK {
		t.Fatalf("initiate: %d %s", code, body)
	}
	var initiated struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(body, &initiated); err != nil {
		t.Fatal(err)
	}
	// Same upload id, different key: must not be usable.
	u := fmt.Sprintf("%s/mybucket/b/other.bin?partNumber=1&uploadId=%s", srv.URL, initiated.UploadID)
	code, body = doSigned(t, http.MethodPut, u, []byte("hijack"))
	if code != http.StatusNotFound {
		t.Errorf("upload id accepted for a different key: %d %s", code, body)
	}
}
