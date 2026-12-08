package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

type formHead struct {
	ID    string
	Slug  string
	Title string
}

type formVer struct {
	ID         string
	FormID     string
	Number     int
	Definition string
}

func (s *Server) currentVersion(ctx context.Context, formID string) (formVer, error) {
	var v formVer
	err := s.c.DB.QueryRowContext(ctx, `SELECT id, form_id, version_number, definition_json FROM form_versions
		WHERE form_id = $1 ORDER BY version_number DESC LIMIT 1`, formID).Scan(&v.ID, &v.FormID, &v.Number, &v.Definition)
	if err == sql.ErrNoRows {
		return v, notFound()
	}
	return v, err
}

func (s *Server) versionByID(ctx context.Context, id string) (formVer, error) {
	var v formVer
	err := s.c.DB.QueryRowContext(ctx, `SELECT id, form_id, version_number, definition_json FROM form_versions WHERE id = $1`, id).
		Scan(&v.ID, &v.FormID, &v.Number, &v.Definition)
	if err == sql.ErrNoRows {
		return v, notFound()
	}
	return v, err
}

func parseDefinition(raw string) (forms.Form, error) {
	var f forms.Form
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		return f, unprocessable("the form definition is not valid", nil)
	}
	return f, nil
}

func (s *Server) formsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.ensureSeed(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.formList(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

func (s *Server) createFormAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	raw, ok := s.readFormEdit(w, r, v)
	if !ok {
		return
	}
	tx, key, out, err := s.beginFormRequest(r, v, "create", raw)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	if out != nil {
		s.finishFormRequest(w, r, tx, key, out)
		return
	}
	def, title, rules, err := decodeFormBody(raw)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id := newID()
	slug := def.ID
	if slug == "" {
		slug = id
	}
	if err := s.insertFormTx(r.Context(), tx, id, slug, title, def, rules, raw); err != nil {
		s.fail(w, r, err)
		return
	}
	s.finishFormRequest(w, r, tx, key, map[string]any{"id": id, "version": one})
}

func (s *Server) formAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	head, ver, err := s.formHead(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	triage, rules, err := s.formRules(r.Context(), ver.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": head.ID, "slug": head.Slug, "title": head.Title, "version": ver.Number, "version_id": ver.ID, "definition": json.RawMessage(ver.Definition), "triage_maps": triage, "disqualifiers": rules})
}

func (s *Server) saveFormAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	head, prev, err := s.formHead(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	raw, ok := s.readFormEdit(w, r, v)
	if !ok {
		return
	}
	tx, key, out, err := s.beginFormRequest(r, v, "save:"+head.ID, raw)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	if out != nil {
		s.finishFormRequest(w, r, tx, key, out)
		return
	}
	def, title, rules, err := decodeFormBody(raw)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if title != "" {
		def.Title = title
	}
	if def.Title == "" {
		def.Title = head.Title
	}
	verID := newID()
	now := s.now()
	var current int
	if err := tx.QueryRowContext(r.Context(), `SELECT (SELECT max(version_number) FROM form_versions WHERE form_id=f.id) FROM forms f WHERE id=$1 FOR UPDATE`, head.ID).Scan(&current); err != nil {
		s.fail(w, r, err)
		return
	}
	next := current + one
	b, _ := json.Marshal(def)
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO form_versions (id, form_id, version_number, definition_json, created_at) VALUES ($1,$2,$3,$4,$5)`,
		verID, head.ID, next, string(b), now); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO triage_maps (id, form_version_id, option_value, track_ids_json)
		SELECT md5(random()::text || id), $2, option_value, track_ids_json FROM triage_maps WHERE form_version_id = $1`, prev.ID, verID); err != nil {
		s.fail(w, r, err)
		return
	}
	if rules == nil {
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO disqualifier_rules (id, form_version_id, field_id, op, value_json, message)
 SELECT md5(random()::text || id), $2, field_id, op, value_json, message FROM disqualifier_rules WHERE form_version_id = $1`, prev.ID, verID); err != nil {
			s.fail(w, r, err)
			return
		}
	} else if err := insertRules(r.Context(), tx, verID, rules); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := saveTriage(r.Context(), tx, verID, raw); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE forms SET title = $2, updated_at = $3 WHERE id = $1`, head.ID, def.Title, now); err != nil {
		s.fail(w, r, err)
		return
	}

	s.finishFormRequest(w, r, tx, key, map[string]any{"id": head.ID, "version": next, "version_id": verID, "previous_version_id": prev.ID})
}

func (s *Server) previewAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	_, ver, err := s.formHead(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	def, err := parseDefinition(ver.Definition)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	aud := forms.Audience(r.URL.Query().Get("audience"))
	if aud == "" {
		aud = forms.AudienceStaff
	}
	if aud != forms.AudienceStaff && aud != forms.AudienceClient && aud != forms.AudiencePublic {
		s.fail(w, r, unprocessable("Choose staff, client or public for the preview.", nil))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audience": aud, "version": ver.Number, "html": renderDef(def, aud)})
}

func (s *Server) sendQuestionnaireAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.createQuestionnaireSend(w, r, v, r.PathValue("matter_id"), m)
}

func (s *Server) matterVisible(ctx context.Context, tok, matterID string) error {
	if matterID == "" {
		return unprocessable("a matter is required", nil)
	}
	var row coreMatter
	if err := s.call(ctx, http.MethodGet, "/api/v1/matters/"+url.PathEscape(matterID), tok, nil, &row); err != nil || row.ID == "" {
		return notFound()
	}
	return nil
}

func (s *Server) matterQuestionnairesAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.matterVisible(r.Context(), v.Token, r.PathValue("matter_id")); err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.listSends(r.Context(), r.PathValue("matter_id"), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows, "portal": s.portalNote(r.Context(), v.Token)})
}

func (s *Server) sendAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	view, err := s.sendView(r.Context(), r.PathValue("id"), v, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) autosaveAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.applyAnswers(r, v, false); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) answerAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	sendID := r.PathValue("id")
	qid := r.PathValue("question_id")
	def, _, err := s.sendForm(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ans, err := s.loadAnswers(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	a := ans.Get(qid)
	field, ok := def.FieldByID(qid)
	if ok && field.Type == forms.TypeMasked {
		value := ""
		if !a.Empty() && !a.Unknown {
			value = "***-**-****"
		}
		writeJSON(w, http.StatusOK, map[string]any{"value": value, "sealed": true, "unknown": a.Unknown})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"value": a.Value, "unknown": a.Unknown})
}

func (s *Server) sendCreateAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.createQuestionnaireSend(w, r, v, firstNonEmpty(str(m, "matter_id"), r.PathValue("matter_id")), m)
}

func (s *Server) submitAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.applyAnswers(r, v, true); err != nil {
		if wantsPage(r) != "" {
			if ie, ok := err.(*inputError); ok {
				if issues, ok := ie.Extra["issues"].(forms.Issues); ok {
					def, _, _ := s.sendForm(r.Context(), r.PathValue("id"))
					existing, _ := s.loadAnswers(r.Context(), r.PathValue("id"))
					posted, _ := s.postedAnswers(r, def)
					s.renderClientSend(w, r, v, r.PathValue("id"), forms.MergeFormSubmit(existing, posted, def), issues, "", http.StatusUnprocessableEntity)
					return
				}
			}
		}
		s.fail(w, r, err)
		return
	}
	sendID := r.PathValue("id")
	view, err := s.sendView(r.Context(), sendID, v, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		s.render(w, http.StatusOK, "questionnaire_result", map[string]any{"Title": "Questionnaire submitted", "Context": v.Token, "Message": "Thank you. Your answers have been submitted. You can still change them.", "Client": true, "SendID": sendID})
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) editAnswerAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sendID := r.PathValue("id")
	qid := r.PathValue("question_id")
	def, _, err := s.sendForm(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	field, found := def.FieldByID(qid)
	if !found {
		s.fail(w, r, unprocessable("Choose a question from this questionnaire.", nil))
		return
	}
	ans := forms.Answer{Value: m["value"]}
	if wantsPage(r) != "" {
		posted := forms.ParseFormAnswers(forms.Form{Tracks: []forms.Track{{Screens: []forms.Screen{{Fields: []forms.Field{field}}}}}}, r.Form)
		ans = posted.Get(qid)
	}
	if truth(m, "unknown") {
		ans = forms.Answer{Unknown: true}
	}
	existing, err := s.loadAnswers(r.Context(), sendID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	patch := forms.MergeFormSubmit(existing, forms.Answers{qid: ans}, forms.Form{Tracks: []forms.Track{{Screens: []forms.Screen{{Fields: []forms.Field{field}}}}}})
	if issues := forms.Validate(forms.Form{Tracks: []forms.Track{{Screens: []forms.Screen{{Fields: []forms.Field{field}}}}}}, patch, forms.AudienceStaff); len(issues) > zero {
		s.fail(w, r, unprocessable("Please check this answer.", map[string]any{"issues": issues}))
		return
	}
	if err := forms.SealAnswers(r.Context(), s, def, patch); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.upsertAnswer(r.Context(), sendID, qid, patch.Get(qid), v, true); err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		s.render(w, http.StatusOK, "questionnaire_result", map[string]any{"Title": "Answer saved", "Context": v.Token, "Message": "The answer was saved. The change is in the edit history.", "SendID": sendID})
		return
	}
	view, err := s.sendView(r.Context(), sendID, v, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) applyAnswers(r *http.Request, v viewer, submit bool) error {
	sendID := r.PathValue("id")
	def, ver, err := s.sendForm(r.Context(), sendID)
	if err != nil {
		return err
	}
	existing, err := s.loadAnswers(r.Context(), sendID)
	if err != nil {
		return err
	}
	posted, err := s.postedAnswers(r, def)
	if err != nil {
		return err
	}
	for id := range posted {
		if _, ok := def.FieldByID(id); !ok {
			return unprocessable("Choose a question from this questionnaire.", nil)
		}
	}
	merged := forms.MergeFormSubmit(existing, posted, def)
	if err := forms.SealAnswers(r.Context(), s, def, merged); err != nil {
		return err
	}
	if submit {
		aud := forms.AudienceClient
		if v.firm() {
			aud = forms.AudienceStaff
		}
		if issues := forms.Validate(def, merged, aud); len(issues) > zero {
			extra := map[string]any{"issues": issues}
			return unprocessable("the questionnaire still needs a few answers", extra)
		}
	}
	for id, ans := range merged {
		if err := s.upsertAnswer(r.Context(), sendID, id, ans, v, true); err != nil {
			return err
		}
	}
	if submit {
		if _, err := s.c.DB.ExecContext(r.Context(), `UPDATE form_sends SET state = 'submitted', submitted_at = $2, updated_at = $2 WHERE id = $1`, sendID, s.now()); err != nil {
			return err
		}
		matterID, err := s.sendMatter(r.Context(), sendID)
		if err != nil {
			return err
		}
		if err := s.writeEvent(r.Context(), eventToken(v), sendID+":submitted", "intake.questionnaire_submitted", matterID, "Questionnaire submitted"); err != nil {
			return err
		}
		if err := s.flagDisqualifiers(r.Context(), v, sendID, ver.ID, def, merged, matterID); err != nil {
			return err
		}
	} else {
		if _, err := s.c.DB.ExecContext(r.Context(), `UPDATE form_sends SET updated_at = $2 WHERE id = $1`, sendID, s.now()); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) postedAnswers(r *http.Request, def forms.Form) (forms.Answers, error) {
	ct := r.Header.Get("Content-Type")
	if strings.Contains(ct, "application/json") {
		var body struct {
			Answers forms.Answers `json:"answers"`
		}
		dec := json.NewDecoder(r.Body)
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			return nil, unprocessable("the answers could not be read", nil)
		}
		return body.Answers, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, unprocessable("the form could not be read", nil)
	}
	return forms.ParseFormAnswers(def, r.Form), nil
}

func (s *Server) loadAnswers(ctx context.Context, sendID string) (forms.Answers, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT question_id, state, value_json FROM answers WHERE send_id = $1`, sendID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := forms.Answers{}
	for rows.Next() {
		var qid, state, raw string
		if err := rows.Scan(&qid, &state, &raw); err != nil {
			return nil, err
		}
		ans := forms.Answer{}
		if state == "idk" {
			ans.Unknown = true
		} else if raw != "" {
			if err := json.Unmarshal([]byte(raw), &ans); err != nil {
				return nil, err
			}
		}
		out.Set(qid, ans)
	}
	return out, rows.Err()
}

func (s *Server) upsertAnswer(ctx context.Context, sendID, qid string, ans forms.Answer, v viewer, audit bool) error {
	state := "answered"
	if ans.Unknown {
		state = "idk"
	} else if ans.Empty() {
		state = "skipped"
	}
	raw, err := json.Marshal(ans)
	if err != nil {
		return err
	}
	// Masked answers are ciphertext inside the JSON. Refuse to store a plain SSN-looking value.
	sealed := false
	if fieldIsMasked(qid) || strings.Contains(string(raw), forms.CipherPrefix) {
		sealed = strings.Contains(string(raw), forms.CipherPrefix) || ans.Unknown || ans.Empty()
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	id := newID()
	var inserted string
	err = tx.QueryRowContext(ctx, `INSERT INTO answers(id,send_id,question_id,state,value_json,sealed,created_at,updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$7) ON CONFLICT (send_id,question_id) DO NOTHING RETURNING id`, id, sendID, qid, state, string(raw), sealed, s.now()).Scan(&inserted)
	if err == nil {
		if audit {
			if _, err := tx.ExecContext(ctx, `INSERT INTO answer_edits(id,answer_id,old_value_json,new_value_json,editor_role,editor_user_id,created_at) VALUES($1,$2,'{}',$3,$4,$5,$6)`, newID(), id, string(raw), v.role(), v.UserID, s.now()); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	if err != sql.ErrNoRows {
		return err
	}
	var old string
	if err := tx.QueryRowContext(ctx, `SELECT id,value_json FROM answers WHERE send_id=$1 AND question_id=$2 FOR UPDATE`, sendID, qid).Scan(&id, &old); err != nil {
		return err
	}
	if old == string(raw) {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE answers SET state=$2,value_json=$3,sealed=$4,updated_at=$5 WHERE id=$1`, id, state, string(raw), sealed, s.now()); err != nil {
		return err
	}
	if audit {
		if _, err := tx.ExecContext(ctx, `INSERT INTO answer_edits(id,answer_id,old_value_json,new_value_json,editor_role,editor_user_id,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7)`, newID(), id, old, string(raw), v.role(), v.UserID, s.now()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) saveAnswerValue(ctx context.Context, sendID, qid, value string, v viewer, audit bool) error {
	return s.upsertAnswer(ctx, sendID, qid, forms.Answer{Value: value}, v, audit)
}

func fieldIsMasked(id string) bool { return id == "ssn" }

func (s *Server) flagDisqualifiers(ctx context.Context, v viewer, sendID, verID string, def forms.Form, ans forms.Answers, matterID string) error {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT field_id,op,value_json,message FROM disqualifier_rules WHERE form_version_id=$1`, verID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var field, op, val, msg string
		if err := rows.Scan(&field, &op, &val, &msg); err != nil {
			return err
		}
		if !ruleMatches(op, val, ans.Get(field)) {
			continue
		}
		var answerID string
		if err := s.c.DB.QueryRowContext(ctx, `SELECT id FROM answers WHERE send_id=$1 AND question_id=$2`, sendID, field).Scan(&answerID); err != nil {
			return err
		}
		if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO answer_edits(id,answer_id,old_value_json,new_value_json,editor_role,editor_user_id,created_at) SELECT $1,$2,'',$3,'flag',$4,$5 WHERE NOT EXISTS(SELECT 1 FROM answer_edits WHERE answer_id=$2 AND editor_role='flag' AND new_value_json=$3)`, newID(), answerID, msg, v.UserID, s.now()); err != nil {
			return err
		}
		if err := s.writeEvent(ctx, eventToken(v), sendID+":flag:"+field, "intake.flagged", matterID, msg); err != nil {
			return err
		}
	}
	return rows.Err()
}

func ruleMatches(op, want string, ans forms.Answer) bool {
	var value any
	if err := json.Unmarshal([]byte(want), &value); err != nil {
		return false
	}
	return forms.Eval(&forms.Condition{Field: "answer", Op: forms.Op(op), Value: value}, forms.Answers{"answer": ans})
}

func (s *Server) sendForm(ctx context.Context, sendID string) (forms.Form, formVer, error) {
	var verID string
	err := s.c.DB.QueryRowContext(ctx, `SELECT form_version_id FROM form_sends WHERE id = $1`, sendID).Scan(&verID)
	if err == sql.ErrNoRows {
		return forms.Form{}, formVer{}, notFound()
	}
	if err != nil {
		return forms.Form{}, formVer{}, err
	}
	ver, err := s.versionByID(ctx, verID)
	if err != nil {
		return forms.Form{}, formVer{}, err
	}
	def, err := parseDefinition(ver.Definition)
	if err != nil {
		return def, ver, err
	}
	var option string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT track_id FROM form_sends WHERE id=$1`, sendID).Scan(&option); err != nil {
		return def, ver, err
	}
	def, err = s.triageForm(ctx, ver.ID, option, def)
	return def, ver, err
}

func (s *Server) sendView(ctx context.Context, sendID string, v viewer, reveal bool) (map[string]any, error) {
	if err := s.sendAccess(ctx, v, sendID); err != nil {
		return nil, err
	}
	var matterID, contactID, verID, state, track string
	var submitted sql.NullTime
	err := s.c.DB.QueryRowContext(ctx, `SELECT matter_id, contact_id, form_version_id, state, track_id, submitted_at FROM form_sends WHERE id = $1`, sendID).
		Scan(&matterID, &contactID, &verID, &state, &track, &submitted)
	if err == sql.ErrNoRows {
		return nil, notFound()
	}
	if err != nil {
		return nil, err
	}
	ver, err := s.versionByID(ctx, verID)
	if err != nil {
		return nil, err
	}
	def, err := parseDefinition(ver.Definition)
	if err != nil {
		return nil, err
	}
	def, err = s.triageForm(ctx, ver.ID, track, def)
	if err != nil {
		return nil, err
	}
	ans, err := s.loadAnswers(ctx, sendID)
	if err != nil {
		return nil, err
	}
	redacted := redactAnswers(def, ans, reveal)
	flags := s.flags(ctx, sendID)
	history := s.history(ctx, sendID)
	total, answered := progress(def, ans)
	out := map[string]any{
		"id": sendID, "matter_id": matterID, "contact_id": contactID, "state": state, "track": track,
		"form_version_id": ver.ID, "version": ver.Number, "answers": redacted, "flags": flags, "history": history,
		"progress": map[string]any{"answered": answered, "total": total}, "editable": state != "closed",
		"form_name": def.Title, "screens": screenProgress(def, ans),
	}
	if err := s.describeSend(ctx, v, sendID, out); err != nil {
		return nil, err
	}
	if submitted.Valid {
		out["submitted_at"] = submitted.Time.UTC().Format("2006-01-02T15:04:05Z07:00")
	}
	if !v.firm() {
		delete(out, "flags")
	}
	return out, nil
}

func redactAnswers(def forms.Form, ans forms.Answers, reveal bool) map[string]any {
	out := map[string]any{}
	for id, a := range ans {
		field, ok := def.FieldByID(id)
		if ok && field.Type == forms.TypeMasked {
			out[id] = map[string]any{"sealed": true, "present": !a.Empty() && !a.Unknown, "unknown": a.Unknown}
			if reveal {
				// Plain text is never placed on an HTTP response. Callers that need the
				// exact value use ReadMasked.
			}
			continue
		}
		out[id] = a
	}
	return out
}

// ReadMasked decrypts one sealed answer. It is the exact read-back for a masked
// value, including a leading zero. HTTP responses do not call it.
func (s *Server) ReadMasked(ctx context.Context, sendID, questionID string) (string, error) {
	def, _, err := s.sendForm(ctx, sendID)
	if err != nil {
		return "", err
	}
	field, ok := def.FieldByID(questionID)
	if !ok || field.Type != forms.TypeMasked {
		return "", notFound()
	}
	ans, err := s.loadAnswers(ctx, sendID)
	if err != nil {
		return "", err
	}
	return forms.DecryptMasked(ctx, s, field.SecretKey, ans.Get(questionID).StringValue())
}

func (s *Server) flags(ctx context.Context, sendID string) []map[string]string {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT a.question_id, e.new_value_json FROM answer_edits e
		JOIN answers a ON a.id = e.answer_id WHERE a.send_id = $1 AND e.editor_role = 'flag' ORDER BY e.created_at`, sendID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []map[string]string
	for rows.Next() {
		var q, msg string
		if err := rows.Scan(&q, &msg); err != nil {
			return out
		}
		out = append(out, map[string]string{"question_id": q, "message": msg})
	}
	if out == nil {
		out = []map[string]string{}
	}
	return out
}

func (s *Server) history(ctx context.Context, sendID string) []map[string]any {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT a.question_id, e.old_value_json, e.new_value_json, e.editor_role, e.editor_user_id, e.created_at
		FROM answer_edits e JOIN answers a ON a.id = e.answer_id
		WHERE a.send_id = $1 AND e.editor_role <> 'flag' ORDER BY e.created_at`, sendID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var q, old, newV, role string
		var user sql.NullString
		var at sql.NullTime
		if err := rows.Scan(&q, &old, &newV, &role, &user, &at); err != nil {
			return out
		}
		out = append(out, map[string]any{"question_id": q, "old": redactStored(old), "new": redactStored(newV), "editor_role": role, "editor_user_id": user.String, "created_at": at.Time.Format("2006-01-02 15:04 MST")})
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out
}

func redactStored(raw string) string {
	if strings.Contains(raw, forms.CipherPrefix) {
		return `{"sealed":true}`
	}
	return raw
}

func progress(def forms.Form, ans forms.Answers) (int, int) {
	total, answered := zero, zero
	for _, sc := range screenProgress(def, ans) {
		total += sc["total"].(int)
		answered += sc["answered"].(int)
	}
	return total, answered
}

func (s *Server) listSends(ctx context.Context, matterID string, v viewer) ([]map[string]any, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT id FROM form_sends WHERE matter_id = $1 ORDER BY created_at DESC`, matterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		view, err := s.sendView(ctx, id, v, false)
		if err != nil {
			if ie, ok := err.(*inputError); ok && ie.Status == http.StatusNotFound {
				continue
			}
			return nil, err
		}
		out = append(out, view)
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, rows.Err()
}

func (s *Server) formHead(ctx context.Context, id string) (formHead, formVer, error) {
	var h formHead
	err := s.c.DB.QueryRowContext(ctx, `SELECT id, slug, title FROM forms WHERE id = $1 OR slug = $1`, id).Scan(&h.ID, &h.Slug, &h.Title)
	if err == sql.ErrNoRows {
		return h, formVer{}, notFound()
	}
	if err != nil {
		return h, formVer{}, err
	}
	ver, err := s.currentVersion(ctx, h.ID)
	return h, ver, err
}

type disqRule struct {
	FieldID string `json:"field_id"`
	Op      string `json:"op"`
	Value   any    `json:"value"`
	Message string `json:"message"`
}

func decodeFormBody(raw []byte) (forms.Form, string, []disqRule, error) {
	var wrap struct {
		Title         string          `json:"title"`
		Definition    json.RawMessage `json:"definition"`
		Disqualifiers []disqRule      `json:"disqualifiers"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return forms.Form{}, "", nil, unprocessable("the form definition is not valid", nil)
	}
	var def forms.Form
	switch {
	case len(wrap.Definition) > zero && string(wrap.Definition) != "null":
		if err := json.Unmarshal(wrap.Definition, &def); err != nil {
			return forms.Form{}, "", nil, unprocessable("the form definition is not valid", nil)
		}
	default:
		if err := json.Unmarshal(raw, &def); err != nil {
			return forms.Form{}, "", nil, unprocessable("the form definition is not valid", nil)
		}
	}
	if wrap.Title != "" {
		def.Title = wrap.Title
	}
	if def.Title == "" {
		def.Title = "Intake form"
	}
	if len(def.Tracks) == zero {
		def.Tracks = SeedForm().Tracks
	}
	var prepareFields func([]forms.Field)
	prepareFields = func(fields []forms.Field) {
		for i := range fields {
			if fields[i].Type == forms.TypeMasked && fields[i].SecretKey == "" {
				fields[i].SecretKey = "answer-" + newID()
			}
			prepareFields(fields[i].Fields)
		}
	}
	for ti := range def.Tracks {
		for si := range def.Tracks[ti].Screens {
			prepareFields(def.Tracks[ti].Screens[si].Fields)
		}
	}
	if err := validateDefinition(def); err != nil {
		return def, "", nil, err
	}
	return def, def.Title, wrap.Disqualifiers, nil
}

func (s *Server) insertFormTx(ctx context.Context, tx *sql.Tx, id, slug, title string, def forms.Form, rules []disqRule, raw []byte) error {
	b, err := json.Marshal(def)
	if err != nil {
		return err
	}
	now := s.now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO forms (id, slug, title, created_at, updated_at) VALUES ($1,$2,$3,$4,$4)`, id, slug, title, now); err != nil {
		return err
	}
	verID := newID()
	if _, err := tx.ExecContext(ctx, `INSERT INTO form_versions (id, form_id, version_number, definition_json, created_at) VALUES ($1,$2,$3,$4,$5)`,
		verID, id, one, string(b), now); err != nil {
		return err
	}
	if err := insertRules(ctx, tx, verID, rules); err != nil {
		return err
	}
	if err := saveTriage(ctx, tx, verID, raw); err != nil {
		return err
	}
	return nil
}

func insertRules(ctx context.Context, tx *sql.Tx, verID string, rules []disqRule) error {
	for _, rule := range rules {
		if rule.FieldID == "" || rule.Message == "" {
			continue
		}
		op := rule.Op
		if op == "" {
			op = "eq"
		}
		val, _ := json.Marshal(rule.Value)
		if _, err := tx.ExecContext(ctx, `INSERT INTO disqualifier_rules (id, form_version_id, field_id, op, value_json, message) VALUES ($1,$2,$3,$4,$5,$6)`,
			newID(), verID, rule.FieldID, op, string(val), rule.Message); err != nil {
			return err
		}
	}
	return nil
}

// The core now owns the portal. A module-list refusal gives no evidence about
// whether a client can open a send. Check a specific recipient at send time.
func (s *Server) portalNote(ctx context.Context, tok string) string { return "" }

func (s *Server) requestDetailsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	matter := r.PathValue("matter_id")
	if err := s.matterVisible(r.Context(), v.Token, matter); err != nil {
		s.fail(w, r, err)
		return
	}
	message := str(m, "message")
	if message == "" {
		s.fail(w, r, unprocessable("Write the details you need from the client.", nil))
		return
	}
	key := firstNonEmpty(r.Header.Get("Idempotency-Key"), str(m, "idempotency_key"), newID())
	if err := s.createNote(r.Context(), v.Token, "questionnaire-details:"+key, matter, "Details requested", message); err != nil {
		s.fail(w, r, err)
		return
	}
	parties, err := s.listParties(r.Context(), v.Token, matter)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	contacts := []string{}
	for _, p := range parties {
		if p.Role == "client" {
			contacts = append(contacts, p.ContactID)
		}
	}
	result := "Your request was saved on the matter."
	if len(contacts) > zero {
		var mail struct {
			Results []struct {
				Status string `json:"status"`
			} `json:"results"`
		}
		err := s.callIdem(r.Context(), http.MethodPost, "/api/v1/mail/messages", v.Token, "questionnaire-details-mail:"+key, map[string]any{"subject": "Details needed for your questionnaire", "text": message, "link_path": "/portal/intake/questionnaire", "matter_id": matter, "to_contact_ids": contacts}, &mail)
		sent := err == nil && len(mail.Results) > zero
		for _, r := range mail.Results {
			sent = sent && r.Status == "sent"
		}
		if sent {
			result += " An email with the portal link was sent to the client."
		} else {
			result += " No email was sent. Ask an admin to check Intake's mail permission and the firm's email settings."
		}
	} else {
		result += " This matter has no client recipient. Add a client party before emailing the request."
	}
	if wantsPage(r) != "" {
		s.render(w, http.StatusOK, "questionnaire_result", map[string]any{"Title": "Details requested", "Context": v.Token, "Message": result, "MatterID": matter})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"requested": true, "portal": "", "message": result})
}

// homeAPI lists leads, submitted questionnaires and flagged answers.
func (s *Server) homeAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.ensureSeed(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	leads, err := s.recentLeads(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	submitted, err := s.recentSubmitted(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	flags, err := s.recentFlags(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"leads": leads, "submitted": submitted, "flags": flags})
}

func (s *Server) recentLeads(ctx context.Context, v viewer) ([]map[string]any, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT id, source, step_reached, created_at, matter_id, fee_status, conflict_hits_json,
 (SELECT count(*) FROM card_declines d WHERE d.workflow_key='public:' || leads.id),
 (SELECT count(*) FROM card_rejections r WHERE r.workflow_key='public:' || leads.id),
 EXISTS(SELECT 1 FROM card_intents i JOIN card_rejections r USING (intent_id) WHERE i.workflow_key='public:' || leads.id)
 AND paid=false AND step_reached NOT IN ('paid','booked')
 AND NOT EXISTS(SELECT 1 FROM approval_resolutions r WHERE r.lead_id=leads.id),
 EXISTS(SELECT 1 FROM card_intents i WHERE i.workflow_key='public:' || leads.id AND NULLIF(i.result_json,'')::jsonb->>'status'='approved')
 AND paid=false AND step_reached NOT IN ('paid','booked')
 AND NOT EXISTS(SELECT 1 FROM bookings b WHERE b.lead_id=leads.id)
 AND NOT EXISTS(SELECT 1 FROM approval_resolutions r WHERE r.lead_id=leads.id)
 FROM leads ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var id, source, step, feeStatus, hits string
		var matter sql.NullString
		var declines, rejections int
		var approvalPending, rejectionUnresolved bool
		var at sql.NullTime
		if err := rows.Scan(&id, &source, &step, &at, &matter, &feeStatus, &hits, &declines, &rejections, &rejectionUnresolved, &approvalPending); err != nil {
			return nil, err
		}
		if matter.Valid && s.matterVisible(ctx, v.Token, matter.String) != nil {
			continue
		}
		out = append(out, map[string]any{"id": id, "source": source, "step": step, "fee_status": feeStatus, "declined_attempts": declines, "approval_pending": approvalPending, "rejected_attempts": rejections, "card_rejection_unresolved": rejectionUnresolved, "conflict_hits": json.RawMessage(hits)})
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, rows.Err()
}

func (s *Server) recentSubmitted(ctx context.Context, v viewer) ([]map[string]any, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT id, matter_id, submitted_at FROM form_sends WHERE state = 'submitted' ORDER BY submitted_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var id, matter string
		var at sql.NullTime
		if err := rows.Scan(&id, &matter, &at); err != nil {
			return nil, err
		}
		if s.matterVisible(ctx, v.Token, matter) != nil {
			continue
		}
		item := map[string]any{"id": id, "matter_id": matter, "date": at.Time.Format("2006-01-02")}
		if err := s.describeSend(ctx, v, id, item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, rows.Err()
}

func (s *Server) recentFlags(ctx context.Context, v viewer) ([]map[string]any, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT a.send_id, a.question_id, e.new_value_json, e.created_at FROM answer_edits e
		JOIN answers a ON a.id = e.answer_id WHERE e.editor_role = 'flag' ORDER BY e.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var send, q, msg string
		var at sql.NullTime
		if err := rows.Scan(&send, &q, &msg, &at); err != nil {
			return nil, err
		}
		if s.sendAccess(ctx, v, send) != nil {
			continue
		}
		item := map[string]any{"send_id": send, "question_id": q, "message": msg, "date": at.Time.Format("2006-01-02")}
		if err := s.describeSend(ctx, v, send, item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, rows.Err()
}

func (s *Server) widgetAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	loc := s.location(r.Context(), v.Token)
	now := s.now().In(loc)
	start := weekStart(now)
	leads, calls, err := s.visibleIntakeCounts(r.Context(), v, start.UTC())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"leads": leads, "calls": calls, "total": leads + calls, "since": start.Format("2006-01-02")})
}

func weekStart(now time.Time) time.Time {
	wd := int(now.Weekday())
	if now.Weekday() == time.Sunday {
		wd = seven
	}
	return time.Date(now.Year(), now.Month(), now.Day(), zero, zero, zero, zero, now.Location()).AddDate(zero, zero, -(wd - one))
}

func eventToken(v viewer) string {
	if v.client() && !v.firm() {
		return ""
	}
	return v.Token
}
