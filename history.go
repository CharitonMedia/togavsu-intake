package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// Questionnaire history brings over what clients had filled in at the portal a firm used
// before: finished questionnaires with the day they were submitted, and unfinished ones
// so the client goes on where they stopped. Only an admin may send it. It tells nobody:
// no email, no timeline row, no flag and no new submission on Intake home beyond the
// record itself. An unfinished answer isn't refused for being incomplete, because it was
// accepted when the client gave it.

type historyQuestionnaire struct {
	SourceID    string        `json:"source_id"`
	MatterID    string        `json:"matter_id"`
	ContactID   string        `json:"contact_id"`
	FormID      string        `json:"form_id"`
	StartedAt   time.Time     `json:"started_at"`
	UpdatedAt   time.Time     `json:"updated_at"`
	SubmittedAt *time.Time    `json:"submitted_at"`
	Answers     forms.Answers `json:"answers"`
}

func (s *Server) historyAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	var in struct {
		Questionnaires []historyQuestionnaire `json:"questionnaires"`
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		s.fail(w, r, unprocessable("The questionnaires could not be read.", nil))
		return
	}
	out, err := s.importQuestionnaires(r.Context(), v, in.Questionnaires)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// importQuestionnaires checks every questionnaire first, then writes them all or none.
func (s *Server) importQuestionnaires(ctx context.Context, v viewer, qs []historyQuestionnaire) ([]map[string]any, error) {
	versions := make([]formVer, len(qs))
	for i := range qs {
		q := &qs[i]
		refuse := func(msg string) error { return unprocessable(msg, map[string]any{"source_id": q.SourceID}) }
		if q.SourceID == "" || q.StartedAt.IsZero() || q.UpdatedAt.Before(q.StartedAt) || q.UpdatedAt.After(s.now()) {
			return nil, refuse("Give each questionnaire its old id, and the real times it was started and last changed.")
		}
		if q.SubmittedAt != nil && (q.SubmittedAt.Before(q.StartedAt) || q.SubmittedAt.After(s.now())) {
			return nil, refuse("Give the real time the questionnaire was submitted.")
		}
		if err := s.matterVisible(ctx, v.Token, q.MatterID); err != nil {
			return nil, err
		}
		parties, err := s.listParties(ctx, v.Token, q.MatterID)
		if err != nil {
			return nil, err
		}
		client := false
		for _, p := range parties {
			client = client || p.ContactID == q.ContactID && p.Role == "client"
		}
		if !client {
			return nil, refuse("Choose a recipient from this matter's clients.")
		}
		_, ver, err := s.formHead(ctx, q.FormID)
		if err != nil {
			return nil, err
		}
		def, err := parseDefinition(ver.Definition)
		if err != nil {
			return nil, err
		}
		versions[i] = ver
		for id := range q.Answers {
			if _, ok := def.FieldByID(id); !ok {
				return nil, unprocessable("The form has no question "+id+".", map[string]any{"source_id": q.SourceID})
			}
		}
		for _, f := range displayedFiles(definitionFields(def), q.Answers, "") {
			if f.Ref == "" {
				continue
			}
			var file struct {
				MatterID string `json:"matter_id"`
			}
			err := s.call(ctx, http.MethodGet, "/api/v1/files/"+url.PathEscape(f.Ref), v.Token, nil, &file)
			if isStatus(err, http.StatusNotFound) || err == nil && file.MatterID != q.MatterID {
				return nil, refuse("A document in this questionnaire isn't on the matter.")
			}
			if err != nil {
				return nil, err
			}
		}
		if err := forms.SealAnswers(ctx, s, def, q.Answers); err != nil {
			return nil, err
		}
	}

	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out := []map[string]any{}
	for i, q := range qs {
		id, added, err := s.addHistory(ctx, tx, versions[i].ID, q)
		if err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"source_id": q.SourceID, "id": id, "added": added})
	}
	return out, tx.Commit()
}

func (s *Server) addHistory(ctx context.Context, tx *sql.Tx, version string, q historyQuestionnaire) (string, bool, error) {
	var id, matter, contact string
	err := tx.QueryRowContext(ctx, `SELECT f.id, f.matter_id, f.contact_id FROM questionnaire_history h JOIN form_sends f ON f.id = h.send_id WHERE h.source_id = $1`, q.SourceID).Scan(&id, &matter, &contact)
	if err == nil {
		if matter != q.MatterID || contact != q.ContactID {
			return "", false, conflictErr("history_moved", "This questionnaire was already brought over for another client or matter.", map[string]any{"source_id": q.SourceID})
		}
		return id, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	id = newID()
	state := "sent"
	var submitted any
	if q.SubmittedAt != nil {
		state, submitted = "submitted", *q.SubmittedAt
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO form_sends (id, matter_id, contact_id, form_version_id, state, created_at, submitted_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		id, q.MatterID, q.ContactID, version, state, q.StartedAt, submitted, q.UpdatedAt); err != nil {
		return "", false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO questionnaire_history (source_id, send_id, created_at) VALUES ($1,$2,$3)`, q.SourceID, id, s.now()); err != nil {
		return "", false, err
	}
	for question, a := range q.Answers {
		kind, raw, sealed, err := storedAnswer(question, a)
		if err != nil {
			return "", false, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO answers (id, send_id, question_id, state, value_json, sealed, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$7)`,
			newID(), id, question, kind, raw, sealed, q.UpdatedAt); err != nil {
			return "", false, err
		}
		// An old number never replaces the one on the contact, which the firm keeps up to
		// date by itself. A new answer from the client is copied there as usual.
		if question == "ssn" && kind == "answered" && sealed {
			if err := markCopied(ctx, tx, q.ContactID, id, raw, q.UpdatedAt, s.now()); err != nil {
				return "", false, err
			}
		}
	}
	return id, true, nil
}
