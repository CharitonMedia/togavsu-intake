package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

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
	if err := s.applyAnswers(r, v, false, false); err != nil {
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
		out := map[string]any{"value": value, "sealed": true, "unknown": a.Unknown}
		// Attorneys, staff and admins read the number in full, as they do on the
		// core contact. A client's view stays masked.
		if v.firm() {
			if plain, found := s.openMasked(r.Context(), def, ans)[qid]; found {
				out["value"], out["masked"] = plain, maskedSSN(plain)
			}
		}
		writeJSON(w, http.StatusOK, out)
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
	if err := s.applyAnswers(r, v, true, false); err != nil {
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
	if v.client() && !v.firm() {
		// The client's resubmission is the revision returning to the reviewer, and
		// it answers the firm's open request on this matter.
		if err := s.answerDetails(r.Context(), sendID); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	view, err := s.sendView(r.Context(), sendID, v, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		d := map[string]any{"Title": "Questionnaire submitted", "Context": v.Token, "Message": "Thank you. Your answers have been submitted. You can still change them.", "Client": true, "SendID": sendID, "InPortal": s.publicFirmDetails(r.Context())}
		s.offerAnotherVisit(r.Context(), v, d)
		s.render(w, http.StatusOK, "questionnaire_result", d)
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
	s.copyIdentifier(r.Context(), v, sendID)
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

// applyAnswers saves the posted answers of one send and, on submit, validates and
// submits it. public is true only for the website visitor's questionnaire
// (publicQuestionnaireSubmit): the form is then the visitor's copy, with no document
// questions, so a required one can't block the visitor and a posted value for one is
// never saved. The caller says so; the role can't, because the public viewer carries
// the client role.
func (s *Server) applyAnswers(r *http.Request, v viewer, submit, public bool) error {
	sendID := r.PathValue("id")
	def, ver, err := s.sendForm(r.Context(), sendID)
	if err != nil {
		return err
	}
	if public {
		def, _ = publicForm(def)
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
			if public {
				// A website visitor has no autosave. Keep what they typed, so the
				// page drawn again, or opened again later, still has it.
				for id, ans := range merged {
					if err := s.upsertAnswer(r.Context(), sendID, id, ans, v, true); err != nil {
						return err
					}
				}
			}
			return unprocessable("Please answer the required questions, then submit again.", extra)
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
	if at := r.PostFormValue("at_screen"); at != "" {
		if _, err := s.c.DB.ExecContext(r.Context(), `INSERT INTO form_send_places (send_id,at_screen) VALUES ($1,$2) ON CONFLICT (send_id) DO UPDATE SET at_screen=EXCLUDED.at_screen`, sendID, at); err != nil {
			return err
		}
	}
	s.copyIdentifier(r.Context(), v, sendID)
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
			return nil, unprocessable("Your answers could not be read. Check the form and submit again.", nil)
		}
		return body.Answers, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, unprocessable("The form could not be read. Reload the page and try again.", nil)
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

// storedAnswer is how the answers table keeps one answer. Masked answers are ciphertext
// inside the JSON already.
func storedAnswer(qid string, ans forms.Answer) (state, raw string, sealed bool, err error) {
	state = "answered"
	if ans.Unknown {
		state = "idk"
	} else if ans.Empty() {
		state = "skipped"
	}
	b, err := json.Marshal(ans)
	if err != nil {
		return "", "", false, err
	}
	raw = string(b)
	if fieldIsMasked(qid) || strings.Contains(raw, forms.CipherPrefix) {
		sealed = strings.Contains(raw, forms.CipherPrefix) || ans.Unknown || ans.Empty()
	}
	return state, raw, sealed, nil
}

func (s *Server) upsertAnswer(ctx context.Context, sendID, qid string, ans forms.Answer, v viewer, audit bool) error {
	state, raw, sealed, err := storedAnswer(qid, ans)
	if err != nil {
		return err
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	id := newID()
	var inserted string
	err = tx.QueryRowContext(ctx, `INSERT INTO answers(id,send_id,question_id,state,value_json,sealed,created_at,updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$7) ON CONFLICT (send_id,question_id) DO NOTHING RETURNING id`, id, sendID, qid, state, raw, sealed, s.now()).Scan(&inserted)
	if err == nil {
		if audit {
			if _, err := tx.ExecContext(ctx, `INSERT INTO answer_edits(id,answer_id,old_value_json,new_value_json,editor_role,editor_user_id,created_at) VALUES($1,$2,'{}',$3,$4,$5,$6)`, newID(), id, raw, v.role(), v.UserID, s.now()); err != nil {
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
	if old == raw {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE answers SET state=$2,value_json=$3,sealed=$4,updated_at=$5 WHERE id=$1`, id, state, raw, sealed, s.now()); err != nil {
		return err
	}
	if audit {
		if _, err := tx.ExecContext(ctx, `INSERT INTO answer_edits(id,answer_id,old_value_json,new_value_json,editor_role,editor_user_id,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7)`, newID(), id, old, raw, v.role(), v.UserID, s.now()); err != nil {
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
		// A rule on a question that isn't in the form given (a document question on
		// the public questionnaire) has no answer to flag.
		if _, ok := def.FieldByID(field); !ok {
			continue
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
	if v.firm() {
		// A client's SSN answer reaches the contact once a firm person opens it.
		s.copyIdentifier(ctx, v, sendID)
	}
	ans, err := s.loadAnswers(ctx, sendID)
	if err != nil {
		return nil, err
	}
	redacted := redactAnswers(def, ans, reveal)
	if v.firm() {
		for id, plain := range s.openMasked(ctx, def, ans) {
			if item, ok := redacted[id].(map[string]any); ok {
				item["masked"] = maskedSSN(plain)
			}
		}
	}
	flags := s.flags(ctx, sendID)
	history := s.history(ctx, sendID)
	requests, err := s.openDetails(ctx, matterID, contactID)
	if err != nil {
		return nil, err
	}
	total, answered := progress(def, ans)
	out := map[string]any{
		"id": sendID, "matter_id": matterID, "contact_id": contactID, "state": state, "track": track,
		"form_version_id": ver.ID, "version": ver.Number, "answers": redacted, "flags": flags, "history": history,
		"details_requests": []map[string]any{},
		"progress":         map[string]any{"answered": answered, "total": total}, "editable": state != "closed",
		"form_name": def.Title, "screens": screenProgress(def, ans),
	}
	if len(requests) > zero {
		out["details_requests"] = detailsView(requests, s.location(ctx, v.Token))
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
			// The list keeps the number sealed. sendView adds the last four digits for
			// firm callers, and the single-answer read returns it in full to them.
			continue
		}
		out[id] = a
	}
	return out
}

// ReadMasked decrypts one sealed answer. It is the exact read-back for a masked
// value, including a leading zero.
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
	// Keep the request for the client's portal, one row per client party. The key
	// makes a retry safe: the same key on the same matter and contact saves once.
	if err := s.recordDetailsRequests(r.Context(), matter, key, message, v.UserID, contacts); err != nil {
		s.fail(w, r, err)
		return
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
		result += " The client sees the request at the top of their questionnaire until they resubmit."
	} else {
		result += " This matter has no client recipient, so the request is not shown to a client yet. Add a client party to the matter."
	}
	if wantsPage(r) != "" {
		s.render(w, http.StatusOK, "questionnaire_result", map[string]any{"Title": "Details requested", "Context": v.Token, "Message": result, "MatterID": matter})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"requested": true, "portal": "", "message": result})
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

func eventToken(v viewer) string {
	if v.client() && !v.firm() {
		return ""
	}
	return v.Token
}
