package intake

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// Uploads are checked by extension, MIME and magic bytes. A renamed executable is
// refused. A PDF is stored as a core file on the matter, visible to the client.

const (
	magicPDF  = "%PDF-"
	magicPNG  = "\x89PNG\r\n\x1a\n"
	magicJPG  = "\xff\xd8\xff"
	magicZIP  = "PK"
	magicOLE  = "\xd0\xcf\x11\xe0"
	magicFTYP = "ftyp"
	magicASF  = "\x30\x26\xb2\x75"
)

// programMagic starts a Windows, Linux or Mac program, or a script.
var programMagic = []string{"MZ", "\x7fELF", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe", "#!"}

// uploadKind is how a known file type starts. Empty magic means plain text. A type the
// firm lists that isn't here is taken by its extension, unless it is a program.
type uploadKind struct {
	media string
	at    int
	magic []string
}

var uploadKinds = map[string]uploadKind{
	"pdf":  {media: "application/pdf", magic: []string{magicPDF}},
	"png":  {media: "image/png", magic: []string{magicPNG}},
	"jpg":  {media: "image/jpeg", magic: []string{magicJPG}},
	"jpeg": {media: "image/jpeg", magic: []string{magicJPG}},
	"gif":  {media: "image/gif", magic: []string{"GIF8"}},
	"heic": {media: "image/heic", at: four, magic: []string{magicFTYP}},
	"heif": {media: "image/heif", at: four, magic: []string{magicFTYP}},
	"mp4":  {media: "video/mp4", at: four, magic: []string{magicFTYP}},
	"wmv":  {media: "video/x-ms-wmv", magic: []string{magicASF}},
	"docx": {media: "application/vnd.openxmlformats-officedocument.wordprocessingml.document", magic: []string{magicZIP}},
	"xlsx": {media: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", magic: []string{magicZIP}},
	"odt":  {media: "application/vnd.oasis.opendocument.text", magic: []string{magicZIP}},
	"zip":  {media: "application/zip", magic: []string{magicZIP}},
	"doc":  {media: "application/msword", magic: []string{magicOLE, "{\\rtf"}},
	"xls":  {media: "application/vnd.ms-excel", magic: []string{magicOLE}},
	"txt":  {media: "text/plain"},
	"ics":  {media: "text/calendar"},
}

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
	// One request carries the whole file here, and it is held in memory. A larger file
	// goes in parts, which is how the questionnaire page sends every file.
	maxMB = min(maxMB, wholeUploadMB)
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
		s.fail(w, r, uploadTooLarge())
		return
	}
	types, _ := s.settings(r.Context())
	if err := checkUpload(hdr.Filename, data, types["upload_types"]); err != nil {
		s.fail(w, r, err)
		return
	}
	sendID := r.PathValue("id")
	question := firstNonEmpty(r.FormValue("question_id"), "papers")
	matterID, err := s.uploadPlace(r.Context(), sendID, question)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name := path.Base(hdr.Filename)
	up, err := s.stageUpload(r.Context(), v.Token, name, mimeFor(path.Ext(name)), matterID, data)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.finishUpload(w, r, v, sendID, question, matterID, up, name)
}

// uploadPlace checks that question takes a document on this send and answers its matter.
func (s *Server) uploadPlace(ctx context.Context, sendID, question string) (string, error) {
	def, _, err := s.sendForm(ctx, sendID)
	if err != nil {
		return "", err
	}
	if field, ok := fileField(definitionFields(def), question); !ok || field.Type != forms.TypeFile {
		return "", unprocessable("Choose a document question from this questionnaire.", nil)
	}
	answers, err := s.loadAnswers(ctx, sendID)
	if err != nil {
		return "", err
	}
	if _, _, err := updateFileAnswer(definitionFields(def), answers, question, ""); err != nil {
		return "", err
	}
	return s.sendMatter(ctx, sendID)
}

// finishUpload makes a staged upload a file on the matter and the question's answer. The
// row takes the upload's own id, so doing it again changes nothing.
func (s *Server) finishUpload(w http.ResponseWriter, r *http.Request, v viewer, sendID, question, matterID, up, name string) {
	def, _, err := s.sendForm(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	fileID, err := s.publishFile(r.Context(), v.Token, up, name, matterID, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	_, err = s.c.DB.ExecContext(r.Context(), `INSERT INTO uploads (id, send_id, file_id, question_id, created_by, created_at) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (id) DO NOTHING`,
		up, sendID, fileID, question, v.UserID, s.now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	answers, err := s.loadAnswers(r.Context(), sendID)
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
	writeJSON(w, http.StatusCreated, map[string]any{"id": up, "file_id": fileID, "question_id": question})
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

// checkUpload refuses a file the firm doesn't take, or one whose first bytes show it is
// something other than its name says. data is the file or its first part.
func checkUpload(name string, data []byte, allow string) error {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	if ext == "" || !allowedExt(ext, allow) {
		return uploadTypeRefused(allow)
	}
	for _, magic := range programMagic {
		if bytes.HasPrefix(data, []byte(magic)) {
			return unprocessable("This file is a program, not a document. Choose another file.", nil)
		}
	}
	kind, known := uploadKinds[ext]
	if !known {
		return nil
	}
	at := data[min(kind.at, len(data)):]
	for _, magic := range kind.magic {
		if bytes.HasPrefix(at, []byte(magic)) {
			return nil
		}
	}
	if len(kind.magic) == zero && bytes.IndexByte(data, byte(zero)) < zero {
		return nil
	}
	return unprocessable("This file isn't a real ."+ext+" file. Open it, save it again, and choose it again.", nil)
}

func uploadTypeRefused(allow string) error {
	return unprocessable("The firm doesn't take this type of file. It takes "+strings.Join(uploadTypes(allow), ", ")+".", nil)
}

// uploadTypes lists the extensions the firm takes, each once, without dots.
func uploadTypes(allow string) []string {
	if strings.TrimSpace(allow) == "" {
		allow = "pdf,jpg,png"
	}
	var out []string
	for _, part := range strings.FieldsFunc(allow, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }) {
		if ext := strings.ToLower(strings.TrimLeft(part, ".")); ext != "" && !slices.Contains(out, ext) {
			out = append(out, ext)
		}
	}
	return out
}

func allowedExt(ext, allow string) bool {
	types := uploadTypes(allow)
	return slices.Contains(types, ext) || ext == "jpeg" && slices.Contains(types, "jpg") || ext == "jpg" && slices.Contains(types, "jpeg")
}

// mimeFor is the type a stored file is served with. It comes from the extension, never
// from the browser that sent the file.
func mimeFor(ext string) string {
	if kind, ok := uploadKinds[strings.ToLower(strings.TrimPrefix(ext, "."))]; ok {
		return kind.media
	}
	return "application/octet-stream"
}

func (s *Server) sendMatter(ctx context.Context, sendID string) (string, error) {
	var matterID string
	err := s.c.DB.QueryRowContext(ctx, `SELECT matter_id FROM form_sends WHERE id = $1`, sendID).Scan(&matterID)
	if err == sql.ErrNoRows {
		return "", notFound()
	}
	return matterID, err
}
