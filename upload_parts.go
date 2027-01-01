package intake

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// A document goes to the core in parts as the browser sends them, so neither this module
// nor the web server in front of it holds a whole file, and a long upload can take a
// fresh context token for each part.

func uploadTooLarge() error {
	return &inputError{Status: http.StatusRequestEntityTooLarge, Code: "payload_too_large", Msg: "The file is larger than the firm takes. Choose a smaller file, or call the firm."}
}

func (s *Server) startUploadAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st, err := s.settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	maxMB, err := strconv.Atoi(strings.TrimSpace(st["upload_size_mb"]))
	if err != nil {
		s.fail(w, r, unprocessable("Set the upload size limit in Intake settings.", nil))
		return
	}
	name := path.Base(str(m, "file_name"))
	size, known := num(m, "size_bytes")
	if !known || size < one {
		s.fail(w, r, unprocessable("This file is empty. Choose another file.", nil))
		return
	}
	if int64(size) > int64(maxMB)*int64(mbBytes) {
		s.fail(w, r, uploadTooLarge())
		return
	}
	if ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), ".")); ext == "" || !allowedExt(ext, st["upload_types"]) {
		s.fail(w, r, uploadTypeRefused(st["upload_types"]))
		return
	}
	sendID, question := r.PathValue("id"), str(m, "question_id")
	matterID, err := s.uploadPlace(r.Context(), sendID, question)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var up struct {
		ID         string `json:"id"`
		ChunkBytes int    `json:"chunk_size_bytes"`
	}
	err = s.call(r.Context(), http.MethodPost, "/api/v1/file-uploads", v.Token, map[string]any{"file_name": name, "size_bytes": size, "media_type": mimeFor(path.Ext(name)), "matter_id": matterID}, &up)
	var ce *coreError
	if errors.As(err, &ce) && ce.Field == "size_bytes" {
		// The core has its own limit on every upload.
		err = uploadTooLarge()
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if up.ChunkBytes < one {
		up.ChunkBytes = eight * mbBytes
	}
	if _, err := s.c.DB.ExecContext(r.Context(), `INSERT INTO upload_parts(upload_id,send_id,question_id,file_name,size_bytes,created_by,created_at) VALUES($1,$2,$3,$4,$5,$6,$7)`, up.ID, sendID, question, name, size, v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"upload_id": up.ID, "part_size_bytes": up.ChunkBytes, "next_offset": zero})
}

type uploadPart struct {
	ID, Question, Name string
	Size, Received     int64
}

func (s *Server) uploadPart(r *http.Request, v viewer) (uploadPart, error) {
	p := uploadPart{ID: r.PathValue("upload_id")}
	err := s.c.DB.QueryRowContext(r.Context(), `SELECT question_id,file_name,size_bytes,received_bytes FROM upload_parts WHERE upload_id=$1 AND send_id=$2 AND created_by=$3`, p.ID, r.PathValue("id"), v.UserID).Scan(&p.Question, &p.Name, &p.Size, &p.Received)
	if err == sql.ErrNoRows {
		return p, notFound()
	}
	return p, err
}

func (s *Server) uploadPartAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	p, err := s.uploadPart(r, v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), ten, float64Bits)
	if err == nil && offset >= int64(zero) && offset < p.Received {
		// The page didn't hear that this part arrived and sent it again.
		writeJSON(w, http.StatusOK, map[string]any{"next_offset": p.Received})
		return
	}
	if err != nil || offset != p.Received {
		s.fail(w, r, conflictErr("upload_offset", "This part doesn't follow the last one. Choose the file again.", map[string]any{"next_offset": p.Received}))
		return
	}
	left := p.Size - p.Received
	data, err := io.ReadAll(io.LimitReader(r.Body, min(left, int64(hundred*mbBytes))+int64(one)))
	if err != nil || len(data) == zero {
		s.fail(w, r, unprocessable("This part of the file didn't arrive. Try again.", nil))
		return
	}
	if int64(len(data)) > left {
		s.fail(w, r, uploadTooLarge())
		return
	}
	if p.Received == int64(zero) {
		st, err := s.settings(r.Context())
		if err == nil {
			err = checkUpload(p.Name, data, st["upload_types"])
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	end := p.Received + int64(len(data))
	// The key is the part's own, so the core answers a repeat of it instead of refusing it.
	hdr := map[string]string{"Content-Type": "application/octet-stream", "Idempotency-Key": "part-" + p.ID + "-" + strconv.FormatInt(p.Received, ten),
		"Content-Range": "bytes " + strconv.FormatInt(p.Received, ten) + "-" + strconv.FormatInt(end-int64(one), ten) + "/" + strconv.FormatInt(p.Size, ten)}
	resp, err := s.request(r.Context(), http.MethodPut, "/api/v1/file-uploads/"+url.PathEscape(p.ID), v.Token, hdr, bytes.NewReader(data))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if _, err := s.c.DB.ExecContext(r.Context(), `UPDATE upload_parts SET received_bytes=GREATEST(received_bytes,$2) WHERE upload_id=$1`, p.ID, end); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"next_offset": end})
}

// finishUploadAPI can be called again after any failure: the core answers a repeated
// complete and publish with the same file, and the row stays, so a page that didn't hear
// the answer gets it again.
func (s *Server) finishUploadAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	p, err := s.uploadPart(r, v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if p.Received != p.Size {
		s.fail(w, r, conflictErr("upload_incomplete", "The whole file hasn't arrived yet. Choose it again.", map[string]any{"next_offset": p.Received}))
		return
	}
	sendID := r.PathValue("id")
	matterID, err := s.uploadPlace(r.Context(), sendID, p.Question)
	if err == nil {
		err = s.call(r.Context(), http.MethodPost, "/api/v1/file-uploads/"+url.PathEscape(p.ID)+"/complete", v.Token, nil, nil)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.finishUpload(w, r, v, sendID, p.Question, matterID, p.ID, p.Name)
}
