package intake

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// The core delivers matter.closed and file.trashed with timestamped HMAC
// signatures. The kit also accepts legacy signatures during upgrades.

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(mbBytes)))
	if err != nil {
		http.Error(w, "unreadable", http.StatusBadRequest)
		return
	}
	if err := modulekit.VerifyWebhookHeaders(s.c.WebhookSecret, r.Header, body, s.now(), s.skew()); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "bad_signature", "message": "the event signature does not verify"})
		return
	}
	var ev struct {
		ID         string `json:"id"`
		Action     string `json:"action"`
		Type       string `json:"type"`
		RecordType string `json:"record_type"`
		RecordID   string `json:"record_id"`
		MatterID   string `json:"matter_id"`
	}
	if err := json.Unmarshal(body, &ev); err != nil || ev.ID == "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "validation_failed", "message": "the event is not readable"})
		return
	}
	if ev.Action == "" {
		ev.Action = ev.Type
	}
	if ev.Action == "" {
		s.fail(w, r, unprocessable("the event type is required", nil))
		return
	}
	if s.c.DB == nil {
		writeJSON(w, http.StatusOK, map[string]any{"handled": false})
		return
	}
	tx, err := s.c.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), `INSERT INTO received_events (id, action, record_type, record_id, matter_id, payload_json, received_at)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7) ON CONFLICT (id) DO NOTHING`,
		ev.ID, ev.Action, ev.RecordType, ev.RecordID, ev.MatterID, string(body), s.now())
	if err != nil {
		s.c.Log.Printf("intake: event %s: %v", ev.ID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal", "message": "the event could not be recorded"})
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if n != int64(zero) {
		switch ev.Action {
		case "matter.closed":
			matter := ev.MatterID
			if matter == "" {
				matter = ev.RecordID
			}
			_, err = tx.ExecContext(r.Context(), `UPDATE form_sends SET state='closed',updated_at=$2 WHERE matter_id=$1 AND state<>'closed'`, matter, s.now())
		case "file.trashed":
			// Clear only the trashed file's current answer. A replacement upload
			// on the same question must survive an old file's delayed event.
			var fileJSON []byte
			fileJSON, err = json.Marshal(ev.RecordID)
			if err == nil {
				_, err = tx.ExecContext(r.Context(), `UPDATE answers a SET value_json='',state='skipped',updated_at=$3
     WHERE sealed=false AND value_json=$2 AND EXISTS
     (SELECT 1 FROM uploads u WHERE u.send_id=a.send_id AND u.question_id=a.question_id AND u.file_id=$1)`, ev.RecordID, string(fileJSON), s.now())
			}
			if err == nil {
				_, err = tx.ExecContext(r.Context(), `DELETE FROM uploads WHERE file_id=$1`, ev.RecordID)
			}
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"handled": n != int64(zero)})
}
