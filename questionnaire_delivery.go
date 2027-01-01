package intake

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func (s *Server) copyFormAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rawRequest, _ := json.Marshal(map[string]any{"idempotency_key": str(m, "idempotency_key")})
	tx, key, out, err := s.beginFormRequest(r, v, "copy:"+r.PathValue("id"), rawRequest)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	if out != nil {
		s.finishFormRequest(w, r, tx, key, out)
		return
	}
	h, ver, err := s.formHead(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	triage, rules, err := s.formRules(r.Context(), ver.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	def, err := parseDefinition(ver.Definition)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	def.ID = newID()
	def.Title = h.Title + " copy"
	raw, _ := json.Marshal(editorDraft{def, triage, rules})
	id := newID()
	if err := s.insertFormTx(r.Context(), tx, id, def.ID, def.Title, def, rules, raw); err != nil {
		s.fail(w, r, err)
		return
	}
	s.finishFormRequest(w, r, tx, key, map[string]any{"id": id, "version": one})
}
func (s *Server) archiveFormAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	h, _, err := s.formHead(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := s.c.DB.ExecContext(r.Context(), `INSERT INTO form_archives(form_id,archived_at) VALUES($1,$2) ON CONFLICT(form_id) DO NOTHING`, h.ID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		s.render(w, http.StatusOK, "form_saved", map[string]any{"Title": "Form archived", "Context": v.Token, "ID": h.ID, "Archived": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": h.ID, "archived": true})
}

func (s *Server) createQuestionnaireSend(w http.ResponseWriter, r *http.Request, v viewer, matter string, m map[string]any) {
	var tx *sql.Tx
	fail := func(err error) {
		if tx != nil {
			_ = tx.Rollback()
		}
		if wantsPage(r) != "" {
			status, body := statusOf(err)
			msg, _ := body["message"].(string)
			s.renderSendPage(w, r, v, matter, m, msg, status)
		} else {
			s.fail(w, r, err)
		}
	}
	if err := s.matterVisible(r.Context(), v.Token, matter); err != nil {
		fail(err)
		return
	}
	if err := s.ensureSeed(r.Context()); err != nil {
		fail(err)
		return
	}
	contact := str(m, "contact_id")
	parties, err := s.listParties(r.Context(), v.Token, matter)
	if err != nil {
		fail(err)
		return
	}
	client := false
	for _, p := range parties {
		if p.ContactID == contact && p.Role == "client" {
			client = true
		}
	}
	if !client {
		fail(unprocessable("Choose a recipient from this matter's clients.", nil))
		return
	}
	formID := firstNonEmpty(str(m, "form_id"), SeedForm().ID)
	h, _, err := s.formHead(r.Context(), formID)
	if err != nil {
		fail(err)
		return
	}
	key := firstNonEmpty(r.Header.Get("Idempotency-Key"), str(m, "idempotency_key"))
	if key == "" {
		key = newID()
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(v.UserID+"\x00"+matter+"\x00"+contact+"\x00"+h.ID+"\x00"+str(m, "track")+fmt.Sprint(truth(m, "send_again")))))
	tx, err = s.c.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(err)
		return
	}
	defer tx.Rollback()
	// Serialize all sends of this form, including different versions and request keys.
	var archived sql.NullTime
	if err := tx.QueryRowContext(r.Context(), `SELECT (SELECT archived_at FROM form_archives WHERE form_id=f.id) FROM forms f WHERE id=$1 FOR UPDATE`, h.ID).Scan(&archived); err != nil {
		fail(err)
		return
	}
	var id, stored, versionID string
	var version int
	err = tx.QueryRowContext(r.Context(), `SELECT s.id,q.request_digest,s.form_version_id,v.version_number FROM form_sends s JOIN form_versions v ON v.id=s.form_version_id JOIN questionnaire_requests q ON q.send_id=s.id WHERE q.request_key=$1`, key).Scan(&id, &stored, &versionID, &version)
	replay := err == nil
	if err != nil && err != sql.ErrNoRows {
		fail(err)
		return
	}
	if replay && stored != digest {
		fail(conflictErr("idempotency_conflict", "This send key was used for different details. Open Send questionnaire again.", nil))
		return
	}
	if !replay {
		if archived.Valid {
			fail(unprocessable("This form is archived. Choose another form.", nil))
			return
		}
		var live bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM form_sends s JOIN form_versions v ON v.id=s.form_version_id WHERE s.matter_id=$1 AND v.form_id=$2 AND s.state IN ('sent','submitted'))`, matter, h.ID).Scan(&live); err != nil {
			fail(err)
			return
		}
		if live && !truth(m, "send_again") {
			fail(conflictErr("questionnaire_already_sent", "This matter already has this questionnaire. Open it, or confirm Send again to send another.", nil))
			return
		}
		if err := tx.QueryRowContext(r.Context(), `SELECT id,version_number FROM form_versions WHERE form_id=$1 ORDER BY version_number DESC LIMIT 1`, h.ID).Scan(&versionID, &version); err != nil {
			fail(err)
			return
		}
		// Validate any triage selection before recording the send.
		if opt := str(m, "track"); opt != "" {
			var exists bool
			if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM triage_maps WHERE form_version_id=$1 AND option_value=$2)`, versionID, opt).Scan(&exists); err != nil {
				fail(err)
				return
			}
			if !exists {
				fail(unprocessable("Choose a situation from the triage map.", nil))
				return
			}
		}
		id = newID()
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO form_sends(id,matter_id,contact_id,form_version_id,state,track_id,created_at,updated_at) VALUES($1,$2,$3,$4,'sent',$5,$6,$6)`, id, matter, contact, versionID, str(m, "track"), s.now()); err != nil {
			fail(err)
			return
		}
	}
	if !replay {
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO questionnaire_requests(request_key,send_id,request_digest) VALUES($1,$2,$3)`, key, id, digest); err != nil {
			fail(err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fail(err)
		return
	}
	if err := s.writeEvent(r.Context(), v.Token, id+":sent", "intake.questionnaire_sent", matter, "Questionnaire sent"); err != nil {
		fail(err)
		return
	}
	message := s.deliverQuestionnaire(r.Context(), v, id, matter, contact)
	out := map[string]any{"id": id, "form_version_id": versionID, "version": version, "message": message, "portal": "", "portal_link": "/portal/intake/questionnaire", "replayed": replay}
	if wantsPage(r) != "" {
		d := s.formPageData(r, v, "Questionnaire sent")
		d["SendID"] = id
		d["Message"] = message
		s.render(w, http.StatusOK, "questionnaire_result", d)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) deliverQuestionnaire(ctx context.Context, v viewer, id, matter, contact string) string {
	var message string
	_ = s.c.DB.QueryRowContext(ctx, `SELECT delivery_message FROM questionnaire_requests WHERE send_id=$1`, id).Scan(&message)
	if message != "" {
		return message
	}
	var access struct {
		UserID string `json:"user_id"`
		Active bool   `json:"active"`
	}
	err := s.call(ctx, http.MethodGet, "/api/v1/client-access?contact_id="+url.QueryEscape(contact), v.Token, nil, &access)
	message = "The questionnaire is ready in the client portal."
	if isStatus(err, http.StatusNotFound) {
		emails, readErr := listAll[struct {
			Email       string  `json:"email"`
			Primary     bool    `json:"primary"`
			EffectiveTo *string `json:"effective_to"`
		}](ctx, s, "/api/v1/contact-emails", url.Values{"contact_id": {contact}}, v.Token)
		email := ""
		if readErr == nil {
			for _, row := range emails {
				if row.EffectiveTo != nil && *row.EffectiveTo != "" {
					continue
				}
				if email == "" || row.Primary {
					email = row.Email
				}
				if row.Primary && email != "" {
					break
				}
			}
		}
		switch {
		case readErr != nil || email == "":
			message = "The questionnaire was saved, but this client has no portal access. Add an email address to their contact and give them portal access."
		default:
			if _, grantErr := s.staffPortal(ctx, v.Token, id+":questionnaire-portal", contact, email); grantErr != nil {
				message = "The questionnaire was saved, but Intake could not make this client's portal access. Ask an admin to grant access or approve Intake's client access permission."
			} else {
				err = s.call(ctx, http.MethodGet, "/api/v1/client-access?contact_id="+url.QueryEscape(contact), v.Token, nil, &access)
				if err != nil {
					message = "The questionnaire was saved. Intake could not check this client's portal access after making the account. Ask an admin to check their access."
				} else {
					message = "Portal access was made. The questionnaire is ready in the client portal."
				}
			}
		}
	} else if err != nil {
		message = "The questionnaire was saved. Intake could not check this client's portal access. Ask an admin to check their access."
	}

	if err == nil && !access.Active {
		message = "The questionnaire was saved, but this client's portal account is inactive. Ask an admin to restore their access."
	}
	if err != nil || !access.Active {
		message += " No email was sent because this client can't sign in to the portal yet."
	} else {
		var firm firmProfile
		if err := s.call(ctx, http.MethodGet, "/api/v1/firm-profile", v.Token, nil, &firm); err != nil || strings.TrimSpace(firm.Name) == "" {
			message += " No questionnaire email was sent. Ask an admin to check the firm's name and Intake's firm profile permission."
		} else {
			var mail struct {
				Results []struct {
					Status string `json:"status"`
				} `json:"results"`
			}
			err = s.callIdem(ctx, http.MethodPost, "/api/v1/mail/messages", v.Token, id+":questionnaire-mail", map[string]any{"subject": firm.Name + ": your questionnaire is ready", "text": "Sign in to your client portal and open your questionnaire. Your answers save as you go, so you can finish later.", "link_path": "/portal/intake/questionnaire", "matter_id": matter, "to_contact_ids": []string{contact}}, &mail)
			sent := false
			for _, result := range mail.Results {
				if result.Status == "sent" {
					sent = true
				}
			}
			if err == nil && sent {
				message += " An email with the portal link was sent."
			} else {
				message += " No questionnaire email was sent. Ask an admin to check Intake's mail permission and the firm's email settings."
			}
		}
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE questionnaire_requests SET delivery_message=$2 WHERE send_id=$1`, id, message); err != nil {
		return message
	}
	return message
}

func (s *Server) describeSend(ctx context.Context, v viewer, id string, out map[string]any) error {
	var matter, contact, raw string
	var at time.Time
	if err := s.c.DB.QueryRowContext(ctx, `SELECT s.matter_id,s.contact_id,s.created_at,fv.definition_json FROM form_sends s JOIN form_versions fv ON fv.id=s.form_version_id WHERE s.id=$1`, id).Scan(&matter, &contact, &at, &raw); err != nil {
		return err
	}
	var m coreMatter
	if err := s.call(ctx, http.MethodGet, "/api/v1/matters/"+url.PathEscape(matter), v.Token, nil, &m); err != nil {
		return err
	}
	switch out["state"] {
	case "sent":
		out["state_label"] = "Waiting for your answers"
	case "submitted":
		out["state_label"] = "Submitted"
	default:
		out["state_label"] = "Closed"
	}
	out["matter_name"] = m.Name
	out["matter_number"] = m.Number
	out["sent_at"] = at.In(s.location(ctx, v.Token)).Format("Jan. 2, 2006")
	if v.firm() {
		var c coreContact
		if err := s.call(ctx, http.MethodGet, "/api/v1/contacts/"+url.PathEscape(contact), v.Token, nil, &c); err != nil {
			return err
		}
		out["client_name"] = c.label()
	} else {
		out["client_name"] = "You"
	}

	def, err := parseDefinition(raw)
	if err != nil {
		return err
	}
	out["form_name"] = def.Title
	if history, ok := out["history"].([]map[string]any); ok {
		for _, item := range history {
			field, _ := def.FieldByID(fmt.Sprint(item["question_id"]))
			item["question_label"] = field.Label
			for _, key := range []string{"old", "new"} {
				var a forms.Answer
				raw, _ := item[key].(string)
				_ = json.Unmarshal([]byte(raw), &a)
				text := answerText(field, a)
				if strings.Contains(raw, `"sealed"`) {
					text = "***-**-****"
				}
				item[key+"_text"] = text
			}
			if item["editor_role"] == "client" {
				item["editor_name"] = out["client_name"]
			}
		}
	}

	if history, ok := out["history"].([]map[string]any); ok && v.firm() && len(history) > zero {
		users, err := listAll[struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}](ctx, s, "/api/v1/user-directory", nil, v.Token)
		if err == nil {
			names := map[string]string{}
			for _, u := range users {
				names[u.ID] = u.Name
			}
			for _, item := range history {
				name := names[fmt.Sprint(item["editor_user_id"])]
				if name != "" {
					item["editor_name"] = name
				} else if item["editor_name"] == nil {
					item["editor_name"] = "Former user"
				}
			}
		}
	}
	return nil
}
func screenProgress(def forms.Form, ans forms.Answers) []map[string]any {
	out := []map[string]any{}
	seen := map[string]bool{}
	for _, t := range def.Tracks {
		if !forms.Eval(t.When, ans) {
			continue
		}
		for _, sc := range t.Screens {
			if seen[sc.ID] || !forms.Eval(sc.When, ans) {
				continue
			}
			seen[sc.ID] = true
			total, answered := zero, zero
			for _, f := range forms.VisibleFields(sc, ans, forms.AudienceClient) {
				if f.Type == forms.TypeReadOnly || f.Type == forms.TypeHidden {
					continue
				}
				total++
				a := ans.Get(f.ID)
				if a.Unknown || !a.Empty() {
					answered++
				}
			}
			out = append(out, map[string]any{"title": sc.Title, "answered": answered, "total": total})
		}
	}
	return out
}

func validateDefinition(def forms.Form) error {
	if strings.TrimSpace(def.Title) == "" {
		return unprocessable("Give the form a name.", nil)
	}
	tracks := map[string]bool{}
	questions := map[string]bool{}
	var checkFields func([]forms.Field) error
	checkFields = func(fs []forms.Field) error {
		local := map[string]bool{}
		for _, f := range fs {
			if strings.TrimSpace(f.ID) == "" || local[f.ID] {
				return unprocessable("Give each question a different question key.", nil)
			}
			local[f.ID] = true
			questions[f.ID] = true
			if !forms.KnownType(f.Type) {
				return unprocessable("Choose a supported field type.", nil)
			}
			if f.Type == forms.TypeMasked && f.SecretKey == "" {
				return unprocessable("Set a secret name for each masked question.", nil)
			}
			if f.Type == forms.TypeRepeating {
				if err := checkFields(f.Fields); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, t := range def.Tracks {
		if t.ID == "" || tracks[t.ID] {
			return unprocessable("Give each track a different key.", nil)
		}
		tracks[t.ID] = true
		seen := map[string]bool{}
		for _, sc := range t.Screens {
			if sc.ID == "" || seen[sc.ID] {
				return unprocessable("Give each screen in a track a different key.", nil)
			}
			seen[sc.ID] = true
			if err := checkFields(sc.Fields); err != nil {
				return err
			}
		}
	}
	return nil
}
