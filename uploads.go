package intake

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// Uploads are checked by extension, MIME and magic bytes. A renamed executable is
// refused. A PDF is stored as a core file on the matter, visible to the client.

const (
	magicEXE = "MZ"
	magicPDF = "%PDF-"
	magicPNG = "\x89PNG\r\n\x1a\n"
	magicJPG = "\xff\xd8\xff"
)

func (s *Server) uploadAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	if s.c.DB == nil {
		s.fail(w, r, unprocessable("intake storage is not configured", nil))
		return
	}
	maxMB, err := s.intSetting(r.Context(), "upload_size_mb")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseMultipartForm(int64(maxMB) * int64(mbBytes)); err != nil {
		s.fail(w, r, unprocessable("the upload could not be read", nil))
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		s.fail(w, r, unprocessable("choose a file", nil))
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(maxMB)*int64(mbBytes)+int64(one)))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if int64(len(data)) > int64(maxMB)*int64(mbBytes) {
		s.fail(w, r, &inputError{Status: http.StatusRequestEntityTooLarge, Code: "payload_too_large", Msg: "the file is larger than the firm's limit"})
		return
	}
	types, _ := s.settings(r.Context())
	if err := checkUpload(hdr.Filename, hdr.Header.Get("Content-Type"), data, types["upload_types"]); err != nil {
		s.fail(w, r, err)
		return
	}
	sendID := r.PathValue("id")
	question := firstNonEmpty(r.FormValue("question_id"), "papers")
	def, _, err := s.sendForm(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	field, ok := fileField(definitionFields(def), question)
	if !ok || field.Type != forms.TypeFile {
		s.fail(w, r, unprocessable("Choose a document question from this questionnaire.", nil))
		return
	}
	answers, err := s.loadAnswers(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, _, err := updateFileAnswer(definitionFields(def), answers, question, ""); err != nil {
		s.fail(w, r, err)
		return
	}
	matterID, err := s.sendMatter(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	media := hdr.Header.Get("Content-Type")
	if media == "" {
		media = mimeFor(path.Ext(hdr.Filename))
	}
	up, err := s.stageUpload(r.Context(), v.Token, path.Base(hdr.Filename), media, matterID, data)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	fileID, err := s.publishFile(r.Context(), v.Token, up, path.Base(hdr.Filename), matterID, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id := newID()
	_, err = s.c.DB.ExecContext(r.Context(), `INSERT INTO uploads (id, send_id, file_id, question_id, created_by, created_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		id, sendID, fileID, question, v.UserID, s.now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	answers, err = s.loadAnswers(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	root, answer, err := updateFileAnswer(definitionFields(def), answers, question, fileID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.upsertAnswer(r.Context(), sendID, root, answer, v, true); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "file_id": fileID, "question_id": question})
}

func (s *Server) deleteUploadAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	id := r.PathValue("upload_id")
	if id == "" {
		id = r.PathValue("id")
	}
	var createdBy, fileID, sendID, question string
	err := s.c.DB.QueryRowContext(r.Context(), `SELECT created_by, file_id, send_id,question_id FROM uploads WHERE id = $1`, id).Scan(&createdBy, &fileID, &sendID, &question)
	if err == sql.ErrNoRows {
		s.fail(w, r, notFound())
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if r.PathValue("upload_id") != "" && r.PathValue("id") != sendID {
		s.fail(w, r, notFound())
		return
	}
	if err := s.sendAccess(r.Context(), v, sendID); err != nil {
		s.fail(w, r, err)
		return
	}
	if v.client() && createdBy != v.UserID {
		s.fail(w, r, notFound())
		return
	}
	if !v.client() && !v.firm() {
		s.fail(w, r, notFound())
		return
	}
	ctx := withoutPublicStep(r.Context())
	// The core decides whether this viewer may trash the file.
	tok := v.Token
	var trashed struct {
		ID        string `json:"id"`
		TrashedAt string `json:"trashed_at"`
	}
	if err := s.call(ctx, http.MethodPost, "/api/v1/files/"+url.PathEscape(fileID)+"/trash", tok, map[string]any{}, &trashed); err != nil {
		s.fail(w, r, err)
		return
	}
	if trashed.ID != fileID || trashed.TrashedAt == "" {
		s.fail(w, r, conflictErr("trash_incomplete", "The core did not confirm the file was trashed.", nil))
		return
	}
	answers, err := s.loadAnswers(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	def, _, err := s.sendForm(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if fileAnswerValue(definitionFields(def), answers, question) == fileID {
		root, answer, err := updateFileAnswer(definitionFields(def), answers, question, "")
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if err := s.upsertAnswer(r.Context(), sendID, root, answer, v, true); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if _, err := s.c.DB.ExecContext(r.Context(), `DELETE FROM uploads WHERE id = $1`, id); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func checkUpload(name, contentType string, data []byte, allow string) error {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	if ext == "" || !allowedExt(ext, allow) {
		return unprocessable("this file type is not accepted", nil)
	}
	if bytes.HasPrefix(data, []byte(magicEXE)) {
		return unprocessable("this file is not an accepted document", nil)
	}
	switch ext {
	case "pdf":
		if !bytes.HasPrefix(data, []byte(magicPDF)) {
			return unprocessable("this file is not a PDF", nil)
		}
	case "png":
		if !bytes.HasPrefix(data, []byte(magicPNG)) {
			return unprocessable("this file is not a PNG", nil)
		}
	case "jpg", "jpeg":
		if !bytes.HasPrefix(data, []byte(magicJPG)) {
			return unprocessable("this file is not a JPEG", nil)
		}
	default:
		return unprocessable("this file type is not accepted", nil)
	}
	mt, _, _ := mime.ParseMediaType(contentType)
	if mt != "" && !mimeOK(ext, mt) {
		return unprocessable("the file type does not match its contents", nil)
	}
	return nil
}

func allowedExt(ext, allow string) bool {
	if strings.TrimSpace(allow) == "" {
		allow = "pdf,jpg,png"
	}
	for _, part := range strings.Split(allow, ",") {
		p := strings.ToLower(strings.TrimSpace(part))
		if p == ext || (p == "jpg" && ext == "jpeg") || (p == "jpeg" && ext == "jpg") {
			return true
		}
	}
	return false
}

func mimeOK(ext, mt string) bool {
	switch ext {
	case "pdf":
		return mt == "application/pdf"
	case "png":
		return mt == "image/png"
	case "jpg", "jpeg":
		return mt == "image/jpeg"
	default:
		return false
	}
}

func mimeFor(ext string) string {
	switch strings.ToLower(ext) {
	case ".pdf":
		return "application/pdf"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	default:
		return "application/octet-stream"
	}
}

func (s *Server) sendMatter(ctx context.Context, sendID string) (string, error) {
	var matterID string
	err := s.c.DB.QueryRowContext(ctx, `SELECT matter_id FROM form_sends WHERE id = $1`, sendID).Scan(&matterID)
	if err == sql.ErrNoRows {
		return "", notFound()
	}
	return matterID, err
}
