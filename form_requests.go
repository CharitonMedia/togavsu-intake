package intake

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
)

// Claim and result share the form's transaction. Concurrent retries wait for the
// first transaction, then return its saved result without creating another row.
func (s *Server) beginFormRequest(r *http.Request, v viewer, operation string, raw []byte) (*sql.Tx, string, map[string]any, error) {
	var body map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return nil, "", nil, unprocessable("The form request could not be read. Open the form again.", nil)
	}
	key := firstNonEmpty(r.Header.Get("Idempotency-Key"), r.FormValue("idempotency_key"), str(body, "idempotency_key"), newID())
	delete(body, "idempotency_key")
	canonical, _ := json.Marshal(body)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(v.UserID+"\x00"+operation+"\x00"+string(canonical))))
	tx, err := s.c.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return nil, key, nil, err
	}
	fail := func(err error) (*sql.Tx, string, map[string]any, error) { _ = tx.Rollback(); return nil, key, nil, err }
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO form_requests(request_key,request_digest) VALUES($1,$2) ON CONFLICT(request_key) DO NOTHING`, key, digest); err != nil {
		return fail(err)
	}
	var stored string
	var result sql.NullString
	if err := tx.QueryRowContext(r.Context(), `SELECT request_digest,result_json FROM form_requests WHERE request_key=$1 FOR UPDATE`, key).Scan(&stored, &result); err != nil {
		return fail(err)
	}
	if stored != digest {
		return fail(conflictErr("idempotency_conflict", "This form key was used for different details. Open the form again.", nil))
	}
	if result.Valid {
		var out map[string]any
		if err := json.Unmarshal([]byte(result.String), &out); err != nil {
			return fail(err)
		}
		return tx, key, out, nil
	}
	return tx, key, nil, nil
}

func (s *Server) finishFormRequest(w http.ResponseWriter, r *http.Request, tx *sql.Tx, key string, out map[string]any) {
	raw, err := json.Marshal(out)
	if err == nil {
		_, err = tx.ExecContext(r.Context(), `UPDATE form_requests SET result_json=$2 WHERE request_key=$1`, key, string(raw))
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		s.render(w, http.StatusOK, "form_saved", map[string]any{"Title": "Form saved", "Context": contextToken(r), "ID": out["id"], "Version": out["version"]})
		return
	}
	writeJSON(w, http.StatusCreated, out)
}
