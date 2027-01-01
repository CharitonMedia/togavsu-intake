package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// A preview lets an admin walk the public intake pages on the real site, whether or not
// public intake is on. The pages, checks, fees and open times are the real ones. The
// walk is kept in its own table, so no lead, hold, charge, core record or email can come
// from it. Its step token is made only for a signed-in admin.

type previewKey struct{}

const previewNotice = "Preview. This is what a client sees. No card is charged, no time is booked, no one is emailed, and your entries are deleted within a day."

// previewAPI starts a walk and answers, or opens, its first page.
func (s *Server) previewAPIStart(w http.ResponseWriter, r *http.Request, v viewer) {
	tok, err := s.issueStep("")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	key, err := s.stepKey(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st, err := modulekit.VerifyStepToken(key, tok, s.now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := s.c.DB.ExecContext(r.Context(), `DELETE FROM public_previews WHERE created_at<$1`, s.now().Add(-durationMinutes(hoursPerDay*sixty))); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := s.c.DB.ExecContext(r.Context(), `INSERT INTO public_previews(nonce,created_by,step_reached,payload_json,created_at) VALUES($1,$2,'start','{}',$3)`, st.Nonce, v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	first := "/p/intake/start?" + url.Values{"step_token": {tok}}.Encode()
	if wantsPage(r) != "" {
		http.Redirect(w, r, first, http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": first, "expires_at": time.Unix(st.ExpiresAt, int64(zero)).UTC().Format(time.RFC3339)})
}

// withPreview marks r when its verified step token belongs to an admin's preview.
func (s *Server) withPreview(r *http.Request) (*http.Request, bool) {
	st, err := s.readStep(r)
	if err != nil || st.Nonce == "" {
		return r, false
	}
	if _, err := s.previewLead(r.Context(), st.Nonce); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			s.c.Log.Print("intake: preview lookup failed")
		}
		return r, false
	}
	return r.WithContext(context.WithValue(r.Context(), previewKey{}, st.Nonce)), true
}

func previewNonce(ctx context.Context) string {
	nonce, _ := ctx.Value(previewKey{}).(string)
	return nonce
}

// previewLead reads a walk in the shape the public pages read a lead.
func (s *Server) previewLead(ctx context.Context, nonce string) (leadRow, error) {
	row := leadRow{ID: nonce, Nonce: sql.NullString{String: nonce, Valid: true}, Source: "preview"}
	var area string
	err := s.c.DB.QueryRowContext(ctx, `SELECT step_reached,practice_area_id,payload_json,created_at FROM public_previews WHERE nonce=$1`, nonce).Scan(&row.Step, &area, &row.Payload, &row.Created)
	row.Area = sql.NullString{String: area, Valid: area != ""}
	return row, err
}

func (s *Server) savePreview(ctx context.Context, nonce, step, area string, p leadPayload) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.c.DB.ExecContext(ctx, `UPDATE public_previews SET step_reached=$2,practice_area_id=$3,payload_json=$4 WHERE nonce=$1`, nonce, step, area, string(raw))
	return err
}

// previewNext answers a finished preview step the way the public flow does.
func (s *Server) previewNext(w http.ResponseWriter, r *http.Request, page string) {
	nonce, tok := previewNonce(r.Context()), stepString(r)
	if wantsPage(r) != "" {
		s.publicRedirect(w, r, page, nonce, tok)
		return
	}
	csrf, err := s.csrfFor(r.Context(), tok)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lead_id": nonce, "step_token": tok, "csrf": csrf, "preview": true})
}

// previewBook checks the chosen time as a booking does and keeps it, holding nothing.
func (s *Server) previewBook(w http.ResponseWriter, r *http.Request, m map[string]any) {
	ctx := r.Context()
	lead, p, err := s.previewState(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p.Date, p.Time = str(m, "date"), str(m, "time")
	if at := str(m, "starts_at"); at != "" {
		if p.Date, p.Time, err = s.civilClock(ctx, "", at); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	p.Emergency = truth(m, "emergency") && !p.Free
	p.Format, p.Attorney, err = s.bookingChoice(ctx, "", p.Date, str(m, "format"), str(m, "attorney_user_id"))
	if err == nil {
		err = s.slotAllowed(s.withApprovedDay(ctx, p), "", p.Date, p.Time, p.Format, p.Emergency, p.Attorney)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	fees, err := s.publicFees(ctx, p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	step, page := "booking", "payment"
	if !fees.Enabled {
		step, page = "booked", "questionnaire"
	}
	if err := s.savePreview(ctx, lead.ID, step, areaOf(lead), p); err != nil {
		s.fail(w, r, err)
		return
	}
	s.previewNext(w, r, page)
}

// previewPay moves past the payment page. It reads no card and sends nothing.
func (s *Server) previewPay(w http.ResponseWriter, r *http.Request) {
	lead, p, err := s.previewState(r.Context())
	if err == nil && p.Date == "" {
		err = unprocessable("Choose an appointment first.", nil)
	}
	if err == nil {
		err = s.savePreview(r.Context(), lead.ID, "booked", areaOf(lead), p)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.previewNext(w, r, "questionnaire")
}

func (s *Server) previewState(ctx context.Context) (leadRow, leadPayload, error) {
	var p leadPayload
	lead, err := s.previewLead(ctx, previewNonce(ctx))
	if err == nil {
		err = json.Unmarshal([]byte(lead.Payload), &p)
	}
	return lead, p, err
}

// triedAnswers is what a preview remembers between parts: everything but numbers a client's
// questionnaire would seal, which a walk never stores.
func triedAnswers(def forms.Form, answers forms.Answers) (forms.Answers, error) {
	kept := forms.Answers{}
	for id, answer := range answers {
		field, ok := def.FieldByID(id)
		if !ok || field.Type == forms.TypeMasked {
			continue
		}
		if field.Type == forms.TypeRepeating && !answer.Empty() {
			raw, err := json.Marshal(answer.Value)
			if err != nil {
				return nil, err
			}
			var rows []map[string]any
			if err := json.Unmarshal(raw, &rows); err != nil {
				return nil, err
			}
			for _, row := range rows {
				for _, f := range field.Fields {
					if f.Type == forms.TypeMasked {
						delete(row, f.ID)
					}
				}
			}
			answer.Value = rows
		}
		kept[id] = answer
	}
	return kept, nil
}

// previewQuestionnaire checks the answers as a client's are checked. They stay with the
// walk, so leaving a part and coming back works as it does for a client.
func (s *Server) previewQuestionnaire(w http.ResponseWriter, r *http.Request, st modulekit.StepToken, submit bool) {
	lead, p, err := s.previewState(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if lead.Step != "booked" {
		s.fail(w, r, unprocessable("Confirm your appointment first.", nil))
		return
	}
	saved, err := s.publicDefinition(r.Context(), areaOf(lead), p.FormID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	def, left := publicForm(saved)
	posted, err := s.postedAnswers(r, def)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if p.Tried == nil {
		p.Tried = forms.Answers{}
	}
	answers := forms.MergeFormSubmit(p.Tried, posted, def)
	kept, err := triedAnswers(def, answers)
	if err == nil {
		p.Tried, p.TriedAt = kept, firstNonEmpty(r.PostFormValue("at_screen"), p.TriedAt)
		err = s.savePreview(r.Context(), lead.ID, lead.Step, areaOf(lead), p)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !submit {
		s.publicSectionSaved(w, r, st, lead, def, answers)
		return
	}
	if issues := forms.Validate(def, answers, forms.AudienceClient); len(issues) > zero {
		s.fail(w, r, unprocessable("Please answer the required questions, then submit again.", map[string]any{"issues": issues}))
		return
	}
	if wantsPage(r) == "" {
		writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead.ID, "state": "preview"})
		return
	}
	data := map[string]any{"Public": true, "Firm": s.publicFirmDetails(r.Context()), "Token": stepString(r), "Lead": lead.ID, "Preview": previewNotice}
	s.pageWords(r.Context(), data, "done", data["Firm"].(publicFirm), consultFees{}, p)
	if left {
		data["DocumentsNote"] = s.clientWords(r.Context(), nil)["documents_text"]
	}
	s.render(w, http.StatusOK, "public_submitted", data)
}

// publicDefinition is the questionnaire a website visitor with this practice area answers,
// or the one they picked.
func (s *Server) publicDefinition(ctx context.Context, area, picked string) (forms.Form, error) {
	if err := s.ensureSeed(ctx); err != nil {
		return forms.Form{}, err
	}
	id, err := s.onlineFormID(ctx, area)
	if err != nil {
		return forms.Form{}, err
	}
	_, ver, err := s.formHead(ctx, firstNonEmpty(picked, id))
	if err != nil {
		return forms.Form{}, err
	}
	return parseDefinition(ver.Definition)
}
