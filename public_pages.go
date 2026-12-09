package intake

import (
	"bytes"
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func (s *Server) publicRedirect(w http.ResponseWriter, r *http.Request, page, lead, token string) {
	q := url.Values{"lead": {lead}, "step_token": {token}}
	http.Redirect(w, r, "/p/intake/"+page+"?"+q.Encode(), http.StatusSeeOther)
}

func (s *Server) renderPublicStep(w http.ResponseWriter, r *http.Request, tmpl, title, step, token, csrf string) {
	data := map[string]any{"Title": title, "Public": true, "Step": step, "Token": token, "CSRF": csrf, "CoreCSRF": r.Header.Get(modulekit.PublicCSRFPassHeader), "PublicStep": r.Header.Get(modulekit.PublicStepHeader)}
	ctx := r.Context()
	var lead leadRow
	var p leadPayload
	if step == "booking" || step == "payment" || step == "questionnaire" {
		var err error
		lead, err = s.leadForStep(r, r.URL.Query().Get("lead"))
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if err = s.bindToken(r, lead); err != nil {
			s.fail(w, r, err)
			return
		}
		if err = json.Unmarshal([]byte(lead.Payload), &p); err != nil {
			s.fail(w, r, err)
			return
		}
		data["Lead"], data["Emergency"] = lead.ID, p.Emergency
	}
	switch step {
	case "triage":
		areas, err := s.practiceAreas(ctx, "")
		if err != nil {
			s.fail(w, r, err)
			return
		}
		data["Areas"] = areas
		limit, err := s.intSetting(ctx, "situation_length")
		if err != nil {
			s.fail(w, r, err)
			return
		}
		data["Limit"] = limit
	case "booking":
		format := firstNonEmpty(r.URL.Query().Get("format"), "in_person")
		slots, err := s.offerSlots(ctx, "", p.Emergency, "", format)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		data["Slots"], data["Format"] = slots, format
	case "payment":
		if lead.Step == "paid" || lead.Step == "booked" {
			s.publicRedirect(w, r, "questionnaire", lead.ID, token)
			return
		}
		fees, err := s.consultFees(ctx, "")
		if err != nil {
			s.fail(w, r, err)
			return
		}
		data["Enabled"] = fees.Enabled
		if fees.Enabled {
			amount, err := fees.amount(p.Emergency)
			if err != nil {
				data["Problem"] = err.Error()
			} else {
				data["Amount"] = amount
			}
			proc, card := s.cardProcessor(ctx, "")
			data["Processor"], data["Card"] = proc, card
		}
	case "questionnaire":
		if err := s.matterVisible(ctx, "", p.MatterID); err != nil {
			s.fail(w, r, err)
			return
		}
		if lead.Step != "paid" && lead.Step != "booked" {
			s.fail(w, r, unprocessable("Confirm your appointment first.", nil))
			return
		}
		if err := s.ensurePublicQuestionnaire(r, lead, p); err != nil {
			s.fail(w, r, err)
			return
		}
		def, _, err := s.sendForm(ctx, lead.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		answers, err := s.loadAnswers(ctx, lead.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var b bytes.Buffer
		for _, track := range def.Tracks {
			for _, screen := range track.Screens {
				if forms.Eval(track.When, answers) && forms.Eval(screen.When, answers) {
					if err := forms.RenderScreen(&b, markRequired(screen), answers, forms.AudiencePublic, forms.RenderOptions{}); err != nil {
						s.fail(w, r, err)
						return
					}
				}
			}
		}
		data["Questions"] = template.HTML(b.String())
	}
	s.render(w, http.StatusOK, tmpl, data)
}

// The lead's random id is also its send id. Concurrent page loads reuse one send.
func (s *Server) ensurePublicQuestionnaire(r *http.Request, lead leadRow, p leadPayload) error {
	if err := s.ensureSeed(r.Context()); err != nil {
		return err
	}
	_, ver, err := s.formHead(r.Context(), SeedForm().ID)
	if err != nil {
		return err
	}
	_, err = s.c.DB.ExecContext(r.Context(), `INSERT INTO form_sends(id,matter_id,contact_id,form_version_id,state,track_id,created_at,updated_at) VALUES($1,$2,$3,$4,'sent','',$5,$5) ON CONFLICT(id) DO NOTHING`, lead.ID, p.MatterID, lead.ContactID.String, ver.ID, s.now())
	return err
}

func (s *Server) publicQuestionnaireSubmit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.publicPostToken(w, r); !ok {
		return
	}
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	lead, err := s.leadForStep(r, str(m, "lead_id"))
	if err == nil {
		err = s.bindToken(r, lead)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if lead.Step != "paid" && lead.Step != "booked" {
		s.fail(w, r, unprocessable("Confirm your appointment first.", nil))
		return
	}
	var p leadPayload
	if err := json.Unmarshal([]byte(lead.Payload), &p); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.matterVisible(r.Context(), "", p.MatterID); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.ensurePublicQuestionnaire(r, lead, p); err != nil {
		s.fail(w, r, err)
		return
	}
	var state string
	if err := s.c.DB.QueryRowContext(r.Context(), `SELECT state FROM form_sends WHERE id=$1`, lead.ID).Scan(&state); err != nil {
		s.fail(w, r, err)
		return
	}
	if state == "closed" {
		s.fail(w, r, conflictErr("matter_closed", "This questionnaire is closed.", nil))
		return
	}
	r.SetPathValue("id", lead.ID)
	// Lead binding is the public authorization boundary. Module-owned secrets stay
	// server-side when the regular questionnaire parser seals masked answers.
	r = r.WithContext(withoutPublicStep(r.Context()))
	if err := s.applyAnswers(r, viewer{UserID: "public:" + lead.ID, Roles: []string{"client"}}, true); err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		s.render(w, http.StatusOK, "public_submitted", map[string]any{"Title": "Questionnaire submitted", "Public": true, "Token": stepString(r), "Lead": lead.ID})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead.ID, "state": "submitted"})
}
