package s3

import (
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/object"
	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
)

// completeMultipartRequest is the body of CompleteMultipartUpload.
type completeMultipartRequest struct {
	XMLName xml.Name `xml:"CompleteMultipartUpload"`
	Parts   []struct {
		PartNumber int    `xml:"PartNumber"`
		ETag       string `xml:"ETag"`
	} `xml:"Part"`
}

// maxCompleteBody caps the part manifest: 10k parts of XML is well under this.
const maxCompleteBody = 4 << 20

// postObject dispatches the two POST-based multipart operations.
func (h *Handler) postObject(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch {
	case q.Has("uploads"):
		h.createMultipartUpload(w, r)
	case q.Get("uploadId") != "":
		h.completeMultipartUpload(w, r)
	default:
		writeS3Error(w, r, http.StatusNotImplemented, "NotImplemented", "unsupported POST on object")
	}
}

func (h *Handler) createMultipartUpload(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	key := h.objectKey(r)
	if key == "" {
		writeS3Error(w, r, http.StatusBadRequest, "InvalidArgument", "empty key")
		return
	}
	uploadID, normKey, err := h.objects.CreateMultipartUpload(r.Context(), bucket, key,
		object.PutOpts{ContentType: r.Header.Get("Content-Type")})
	if err != nil {
		h.mapObjectErr(w, r, err)
		return
	}
	type result struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		Xmlns    string   `xml:"xmlns,attr"`
		Bucket   string   `xml:"Bucket"`
		Key      string   `xml:"Key"`
		UploadID string   `xml:"UploadId"`
	}
	writeXML(w, http.StatusOK, result{
		Xmlns: s3Xmlns, Bucket: bucket, Key: normKey, UploadID: uploadID,
	})
}

func (h *Handler) uploadPart(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	key := h.objectKey(r)
	q := r.URL.Query()
	partNumber, err := strconv.Atoi(q.Get("partNumber"))
	if err != nil {
		writeS3Error(w, r, http.StatusBadRequest, "InvalidArgument", "bad partNumber")
		return
	}
	body := http.MaxBytesReader(w, r.Body, h.objects.MaxBody())
	etag, err := h.objects.UploadPart(r.Context(), bucket, key, q.Get("uploadId"), partNumber, body)
	if err != nil {
		h.mapMultipartErr(w, r, err)
		return
	}
	w.Header().Set("ETag", strconv.Quote(etag))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) completeMultipartUpload(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	key := h.objectKey(r)
	uploadID := r.URL.Query().Get("uploadId")

	// Read the body to EOF before parsing: the SigV4 payload check only fires
	// once the body is fully consumed, and an XML decoder can stop at the
	// closing tag, which would leave the manifest unverified.
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxCompleteBody))
	if err != nil {
		h.mapMultipartErr(w, r, err)
		return
	}
	var req completeMultipartRequest
	if err := xml.Unmarshal(raw, &req); err != nil {
		writeS3Error(w, r, http.StatusBadRequest, "MalformedXML", "cannot parse part list")
		return
	}
	parts := make([]object.CompletedPart, 0, len(req.Parts))
	for _, p := range req.Parts {
		parts = append(parts, object.CompletedPart{PartNumber: p.PartNumber, ETag: p.ETag})
	}

	res, err := h.objects.CompleteMultipartUpload(r.Context(), bucket, key, uploadID, parts)
	if err != nil {
		h.mapMultipartErr(w, r, err)
		return
	}
	type result struct {
		XMLName  xml.Name `xml:"CompleteMultipartUploadResult"`
		Xmlns    string   `xml:"xmlns,attr"`
		Location string   `xml:"Location"`
		Bucket   string   `xml:"Bucket"`
		Key      string   `xml:"Key"`
		ETag     string   `xml:"ETag"`
	}
	writeXML(w, http.StatusOK, result{
		Xmlns:    s3Xmlns,
		Location: r.URL.Path,
		Bucket:   res.Bucket,
		Key:      res.Key,
		ETag:     strconv.Quote(res.ETag),
	})
}

func (h *Handler) abortMultipartUpload(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	key := h.objectKey(r)
	if err := h.objects.AbortMultipartUpload(r.Context(), bucket, key, r.URL.Query().Get("uploadId")); err != nil {
		h.mapMultipartErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listParts(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	key := h.objectKey(r)
	uploadID := r.URL.Query().Get("uploadId")
	parts, err := h.objects.ListParts(r.Context(), bucket, key, uploadID)
	if err != nil {
		h.mapMultipartErr(w, r, err)
		return
	}
	type partXML struct {
		PartNumber   int    `xml:"PartNumber"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int64  `xml:"Size"`
	}
	type result struct {
		XMLName  xml.Name  `xml:"ListPartsResult"`
		Xmlns    string    `xml:"xmlns,attr"`
		Bucket   string    `xml:"Bucket"`
		Key      string    `xml:"Key"`
		UploadID string    `xml:"UploadId"`
		Parts    []partXML `xml:"Part"`
	}
	out := result{Xmlns: s3Xmlns, Bucket: bucket, Key: key, UploadID: uploadID}
	for _, p := range parts {
		out.Parts = append(out.Parts, partXML{
			PartNumber:   p.PartNumber,
			LastModified: time.UnixMilli(p.LastModified).UTC().Format(time.RFC3339),
			ETag:         strconv.Quote(p.ETag),
			Size:         p.Size,
		})
	}
	writeXML(w, http.StatusOK, out)
}

func (h *Handler) listMultipartUploads(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	uploads, err := h.objects.ListMultipartUploads(r.Context(), bucket, r.URL.Query().Get("prefix"))
	if err != nil {
		h.mapMultipartErr(w, r, err)
		return
	}
	type uploadXML struct {
		Key       string `xml:"Key"`
		UploadID  string `xml:"UploadId"`
		Initiated string `xml:"Initiated"`
	}
	type result struct {
		XMLName xml.Name    `xml:"ListMultipartUploadsResult"`
		Xmlns   string      `xml:"xmlns,attr"`
		Bucket  string      `xml:"Bucket"`
		Uploads []uploadXML `xml:"Upload"`
	}
	out := result{Xmlns: s3Xmlns, Bucket: bucket}
	for _, u := range uploads {
		out.Uploads = append(out.Uploads, uploadXML{
			Key: u.Key, UploadID: u.UploadID,
			Initiated: time.UnixMilli(u.CreatedAt).UTC().Format(time.RFC3339),
		})
	}
	writeXML(w, http.StatusOK, out)
}

// mapMultipartErr translates multipart-specific failures to S3 error codes.
func (h *Handler) mapMultipartErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, meta.ErrNotFound):
		writeS3Error(w, r, http.StatusNotFound, "NoSuchUpload",
			"upload id is unknown, already completed, or does not belong to this key")
	case errors.Is(err, object.ErrInvalidPart):
		writeS3Error(w, r, http.StatusBadRequest, "InvalidPart", err.Error())
	case errors.Is(err, pathutil.ErrInvalidKey):
		writeS3Error(w, r, http.StatusBadRequest, "InvalidArgument", err.Error())
	default:
		h.mapObjectErr(w, r, err)
	}
}
