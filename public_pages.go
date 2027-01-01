package intake

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func (s *Server) publicRedirect(w http.ResponseWriter, r *http.Request, page, lead, token string) {
	q := url.Values{"lead": {lead}, "step_token": {token}}
	publicGo(w, r, "/p/intake/"+page+"?"+q.Encode())
}

// publicGo sends the visitor on. The page's own script asks for the address instead and
// goes there itself, since a script on a public page can't follow the visitor off it.
func publicGo(w http.ResponseWriter, r *http.Request, to string) {
	if r.PostFormValue("answer") == "next" {
		writeJSON(w, http.StatusOK, map[string]string{"next": to})
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

type publicFormProblem struct {
	Status  int
	Message string
	Code    string
	Issues  any
}
type publicProblemKey struct{}
type publicBrowserKey struct{}
type publicFeeDueKey struct{}

const publicFeeDueMessage = "We couldn't take your payment online, and that's all right. Your time is yours, and we'll contact you about the consultation fee."

// coreCSRF is the core's form token for the next post. The core hands it over on a page
// load. A post from a browser that holds back cookies has none, so a page drawn again
// with a problem keeps the token the core just accepted with that post.
func coreCSRF(r *http.Request) string {
	return firstNonEmpty(r.Header.Get(modulekit.PublicCSRFPassHeader), r.PostFormValue("csrf"))
}

func (s *Server) renderPublicStep(w http.ResponseWriter, r *http.Request, tmpl, step, token, csrf string) {
	data := map[string]any{"Public": true, "Step": step, "Token": token, "CSRF": csrf, "CoreCSRF": coreCSRF(r), "PublicStep": r.Header.Get(modulekit.PublicStepHeader)}
	firm := s.publicFirmDetails(r.Context())
	data["Firm"] = firm
	preview := previewNonce(r.Context()) != ""
	if preview {
		data["Preview"] = previewNotice
	}
	status, missed := http.StatusOK, map[string]string{}
	if problem, ok := r.Context().Value(publicProblemKey{}).(publicFormProblem); ok {
		status = problem.Status
		data["Problem"] = problem.Message
		data["Code"] = problem.Code
		data["Values"] = r.Form
		if issues, ok := problem.Issues.(forms.Issues); ok {
			for _, issue := range issues {
				missed[issue.Field] = issue.Message
				if issue.Code == "required" {
					missed[issue.Field] = "Please answer this question."
				}
			}
		}
	}
	ctx := r.Context()
	var lead leadRow
	var p leadPayload
	if step == "booking" || step == "payment" || step == "questionnaire" || step == "case" {
		var err error
		lead, err = s.leadForStep(r, firstNonEmpty(r.URL.Query().Get("lead"), r.FormValue("lead_id")))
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
		if withFirm(lead.Step) && step != "case" {
			s.publicRedirect(w, r, "case", lead.ID, token)
			return
		}
		data["Lead"], data["Emergency"] = lead.ID, p.Emergency
		if step == "payment" {
			data["Payer"] = p
		}
	}
	fees, err := s.publicFees(ctx, p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	switch step {
	case "orientation", "triage":
		if err := s.visitData(ctx, data, fees); err != nil {
			s.fail(w, r, err)
			return
		}
		areas, err := s.offeredAreas(ctx)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if len(areas) == zero {
			s.publicClosed(w, r, status)
			return
		}
		readFirst, err := s.reviewAreas(ctx)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if asked, err := s.caseOnlyArea(ctx, readFirst, r); err != nil {
			s.fail(w, r, err)
			return
		} else if asked != nil {
			areas, data["CaseOnly"] = []clientArea{*asked}, true
		}
		for _, first := range readFirst {
			for i := range areas {
				if areas[i].ID == first.AreaID {
					areas[i].ReadFirst = true
				}
			}
		}
		data["Areas"], data["UrgentCost"], data["Home"] = areas, urgentCost(fees), homeOf(firm.Address)
		// A link from the firm's website can name the help the person was reading about.
		data["Asked"] = r.URL.Query().Get("pa")
		for _, a := range areas {
			if asked := plainName(r.URL.Query().Get("pa")); asked != "" && (strings.HasPrefix(plainName(a.Name), asked) || strings.HasPrefix(plainName(a.Shown()), asked)) {
				data["Picked"] = a.ID
				break
			}
		}
		if data["AddressRequired"], err = s.boolSetting(ctx, "public_address_required"); err != nil {
			s.fail(w, r, err)
			return
		}
		st, err := s.settings(ctx)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var referrals []string
		if err = json.Unmarshal([]byte(st["referral_sources_json"]), &referrals); err != nil {
			s.fail(w, r, unprocessable("The intake form isn't available. Please call the firm.", nil))
			return
		}
		data["Referrals"] = referrals
		limit, err := s.intSetting(ctx, "situation_length")
		if err != nil {
			s.fail(w, r, err)
			return
		}
		data["Limit"] = limit
		unsure, err := s.unsureArea(ctx)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		data["AreaOptional"] = unsure != ""
		if known := s.anotherVisitValues(ctx, r.URL.Query().Get("again")); known != nil && data["Values"] == nil && !preview {
			picked, _ := data["Picked"].(string)
			known.Set("practice_area_id", picked)
			if known.Get("region") == "" {
				known.Set("region", homeOf(firm.Address).State)
			}
			data["Values"], data["Again"] = known, true
		}
	case "case":
		if err := s.reviewPageData(r, data, lead, p, status, missed); err != nil {
			s.fail(w, r, err)
			return
		}
	case "schedule", "today":
		data["LinkCode"] = firstNonEmpty(r.URL.Query().Get("code"), r.PostFormValue("code"))
	case "booking":
		var booked bool
		if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bookings WHERE lead_id=$1)`, lead.ID).Scan(&booked); err != nil {
			s.fail(w, r, err)
			return
		}
		if booked {
			data["FinishURL"] = "/p/intake/payment?" + url.Values{"lead": {lead.ID}, "step_token": {token}}.Encode()
			break
		}
		format := firstNonEmpty(r.FormValue("format"), r.URL.Query().Get("format"), "in_person")
		slots, today, err := s.visitorSlots(s.withApprovedDay(ctx, p), p.Emergency, format, r.Method == http.MethodGet && r.URL.Query().Get("day") != "")
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if slots, err = s.freeSlots(ctx, p, slots); err != nil {
			s.fail(w, r, err)
			return
		}
		if today && !preview {
			if today, err = s.askToday(ctx, lead.ID); err != nil {
				s.fail(w, r, err)
				return
			}
		}
		asked := r.URL.Query().Get("asked") == "true"
		data["AskToday"], data["AskedToday"] = today && !asked, asked
		data["Format"] = format
		data["Picker"] = newTimePicker(slots, firm.zone, r.URL.Query().Get("day"), r.PostFormValue("starts_at"), func(day string) string {
			return "/p/intake/booking?" + url.Values{"lead": {lead.ID}, "step_token": {token}, "format": {format}, "day": {day}}.Encode() + "#times"
		})
	case "payment":
		if lead.Step == "paid" || lead.Step == "booked" {
			s.publicRedirect(w, r, "questionnaire", lead.ID, token)
			return
		}
		data["Enabled"] = fees.Enabled
		if at, err := time.ParseInLocation("2006-01-02 15:04", p.Date+" "+p.Time, firm.zone); err == nil {
			data["When"] = at.Format("Monday, January 2 at 3:04 PM MST")
			data["FormatName"] = map[string]string{"in_person": "in person", "telephone": "by telephone", "video": "by video"}[p.Format]
		}
		if !fees.Enabled {
			data["Message"] = "No charge will be made."
		}
		if fees.Enabled {
			amount, err := fees.amount(p.Emergency)
			if err != nil {
				data["Message"], data["FeeDue"] = publicFeeDueMessage, true
			} else {
				data["Amount"] = amount
			}
			proc, card := s.cardProcessor(ctx, "")
			data["Processor"], data["Card"] = proc, card && data["FeeDue"] != true
		}
	case "questionnaire":
		var feeStatus string
		if err := s.c.DB.QueryRowContext(ctx, `SELECT fee_status FROM leads WHERE id=$1`, lead.ID).Scan(&feeStatus); err == nil {
			if feeStatus == "fee due" {
				data["Message"] = publicFeeDueMessage
			}
			if feeStatus == "off" {
				data["Message"] = "No charge was made."
				if p.Free {
					data["Message"] = "Your consultation is free."
				}
			}
		}
		if preview {
			if inPortal, err := s.boolSetting(ctx, "password_after_booking"); err == nil && inPortal {
				data["Preview"] = previewNotice + " A new client chooses a password first and answers these in your client portal, where they can add documents too."
			}
		}
		if !preview {
			if err := s.matterVisible(ctx, "", p.MatterID); err != nil {
				s.fail(w, r, err)
				return
			}
		}
		if lead.Step != "paid" && lead.Step != "booked" {
			s.fail(w, r, unprocessable("Confirm your appointment first.", nil))
			return
		}
		var saved forms.Form
		var err error
		if preview {
			saved, err = s.publicDefinition(ctx, areaOf(lead), p.FormID)
		} else if err = s.ensurePublicQuestionnaire(ctx, lead, p); err == nil {
			saved, _, err = s.sendForm(ctx, lead.ID)
		}
		var choosing []choiceGroup
		if err == nil {
			choosing, err = s.sendChoices(ctx, lead, p)
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if len(choosing) > zero {
			data["Choosing"] = choosing
			break
		}
		// The visitor's copy: no document questions, and a line that says what to do
		// with documents instead.
		def, left := publicForm(saved)
		if left {
			data["DocumentsNote"] = s.clientWords(ctx, nil)["documents_text"]
		}
		answers, err := s.loadAnswers(ctx, lead.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if preview && p.Tried != nil {
			answers = p.Tried
		}
		fillKnownAnswers(def, answers, p)
		var state, at string
		if err := s.c.DB.QueryRowContext(ctx, `SELECT state,COALESCE((SELECT at_screen FROM form_send_places WHERE send_id=form_sends.id),'') FROM form_sends WHERE id=$1`, lead.ID).Scan(&state, &at); err != nil && !preview {
			s.fail(w, r, err)
			return
		}
		data["Submitted"], data["At"] = state == "submitted", firstNonEmpty(at, p.TriedAt)
		if (status != http.StatusOK || preview && r.Method == http.MethodPost) && state != "submitted" {
			answers = forms.MergeFormSubmit(answers, forms.ParseFormAnswers(def, r.Form), def)
		}
		if data["Questions"], err = publicQuestions(def, answers, missed); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.pageWords(ctx, data, step, firm, fees, p)
	if step == "case" {
		data["Steps"] = reviewSteps(lead.Step)
	} else if step != "orientation" {
		data["Steps"] = publicSteps(step, fees.Enabled)
	}
	s.render(w, status, tmpl, data)
}

type visitPrice struct {
	Tier, Name string
	Cents      int
}

// visitData is what the time and payment parts of the first page need. The fee is read
// again, and checked against what was shown, when it is taken.
func (s *Server) visitData(ctx context.Context, data map[string]any, fees consultFees) (err error) {
	data["Enabled"] = fees.Enabled
	if fees.Enabled {
		var prices []visitPrice
		for _, p := range []visitPrice{{Tier: "standard", Name: "Standard consultation"}, {Tier: "emergency", Name: "Emergency consultation"}} {
			if p.Cents, err = fees.amount(p.Tier == "emergency"); err == nil {
				prices = append(prices, p)
			}
		}
		data["Prices"] = prices
		data["Processor"], data["Card"] = s.cardProcessor(ctx, "")
	}
	data["AskOthers"], err = s.boolSetting(ctx, "public_asks_others")
	return err
}

// publicQuestions draws every section of a questionnaire for a website visitor.
func publicQuestions(def forms.Form, answers forms.Answers, missed map[string]string) (template.HTML, error) {
	var b strings.Builder
	for _, section := range askedSections(def, answers) {
		questions, err := renderAsked(markRequired(section.Screen), answers, forms.AudiencePublic, forms.RenderOptions{Errors: missed})
		if err != nil {
			return "", err
		}
		if questions, err = section.wrap(questions, answers); err != nil {
			return "", err
		}
		b.WriteString(questions)
	}
	return template.HTML(b.String()), nil
}

// plainName compares the names in links and lists: family-law is Family Law.
func plainName(name string) string {
	return strings.ToLower(strings.NewReplacer("-", "", "_", "", " ", "").Replace(name))
}

// publicForm returns a copy of def as a website visitor answers it, and whether
// anything was left out. Visitors aren't signed in, so they can't upload: every
// document question (type file) is removed, those inside repeating groups too. A
// repeating group or a screen left with no questions is dropped. def is not changed.
func publicForm(def forms.Form) (forms.Form, bool) {
	out, left := def, false
	out.Tracks = make([]forms.Track, 0, len(def.Tracks))
	for _, track := range def.Tracks {
		screens := make([]forms.Screen, 0, len(track.Screens))
		for _, screen := range track.Screens {
			fields, cut := withoutFileFields(screen.Fields)
			left = left || cut
			// A part that only explained what to attach has nothing left to ask.
			if cut && !slices.ContainsFunc(fields, func(f forms.Field) bool { return f.Type != forms.TypeReadOnly }) {
				continue
			}
			screen.Fields = fields
			screens = append(screens, screen)
		}
		track.Screens = screens
		out.Tracks = append(out.Tracks, track)
	}
	return out, left
}

// withoutFileFields copies fields without the document questions, and reports whether
// it removed any.
func withoutFileFields(fields []forms.Field) ([]forms.Field, bool) {
	out, left := make([]forms.Field, 0, len(fields)), false
	for _, f := range fields {
		if f.Type == forms.TypeFile {
			left = true
			continue
		}
		if f.Type == forms.TypeRepeating {
			rows, cut := withoutFileFields(f.Fields)
			left = left || cut
			if cut && len(rows) == zero {
				continue
			}
			f.Fields = rows
		}
		out = append(out, f)
	}
	return out, left
}

// The lead's random id is also its send id. Concurrent page loads reuse one send.
func (s *Server) ensurePublicQuestionnaire(ctx context.Context, lead leadRow, p leadPayload) error {
	if err := s.ensureSeed(ctx); err != nil {
		return err
	}
	id, err := s.onlineFormID(ctx, areaOf(lead))
	if err != nil {
		return err
	}
	_, ver, err := s.formHead(ctx, firstNonEmpty(p.FormID, id))
	if err != nil {
		return err
	}
	_, err = s.c.DB.ExecContext(ctx, `INSERT INTO form_sends(id,matter_id,contact_id,form_version_id,state,track_id,created_at,updated_at) VALUES($1,$2,$3,$4,'sent','',$5,$5) ON CONFLICT(id) DO NOTHING`, lead.ID, p.MatterID, lead.ContactID.String, ver.ID, s.now())
	return err
}

func (s *Server) publicQuestionnaireSubmit(w http.ResponseWriter, r *http.Request) {
	s.publicQuestionnairePost(w, r, true)
}

// publicQuestionnaireSave keeps the answers so far and checks one section of them.
func (s *Server) publicQuestionnaireSave(w http.ResponseWriter, r *http.Request) {
	s.publicQuestionnairePost(w, r, false)
}

func (s *Server) publicQuestionnairePost(w http.ResponseWriter, r *http.Request, submit bool) {
	st, ok := s.publicPostToken(w, r)
	if !ok {
		return
	}
	if previewNonce(r.Context()) != "" {
		s.previewQuestionnaire(w, r, st, submit)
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
	if err := s.ensurePublicQuestionnaire(r.Context(), lead, p); err != nil {
		s.fail(w, r, err)
		return
	}
	key := "questionnaire:" + lead.ID
	if err := s.claimCall(r.Context(), key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer s.releaseCall(context.WithoutCancel(r.Context()), key)
	var state string
	if err := s.c.DB.QueryRowContext(r.Context(), `SELECT state FROM form_sends WHERE id=$1`, lead.ID).Scan(&state); err != nil {
		s.fail(w, r, err)
		return
	}
	if state == "submitted" {
		s.fail(w, r, conflictErr("already_submitted", "These answers are already submitted. Call the firm to change them.", nil))
		return
	}
	if state == "closed" {
		s.fail(w, r, conflictErr("matter_closed", "This questionnaire is closed.", nil))
		return
	}
	r.SetPathValue("id", lead.ID)
	// Lead binding is the public authorization boundary. Module-owned secrets stay
	// server-side when the regular questionnaire parser seals masked answers.
	if err := s.applyAnswers(r, viewer{UserID: "public:" + lead.ID, Roles: []string{"client"}}, submit, true); err != nil {
		s.fail(w, r, err)
		return
	}
	if !submit {
		def, _, err := s.sendForm(r.Context(), lead.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		answers, err := s.loadAnswers(r.Context(), lead.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.publicSectionSaved(w, r, st, lead, def, answers)
		return
	}
	if wantsPage(r) != "" {
		data := map[string]any{"Public": true, "Firm": s.publicFirmDetails(r.Context()), "Token": stepString(r), "Lead": lead.ID}
		s.pageWords(r.Context(), data, "done", data["Firm"].(publicFirm), consultFees{}, p)
		if saved, _, err := s.sendForm(r.Context(), lead.ID); err == nil {
			if _, left := publicForm(saved); left {
				data["DocumentsNote"] = s.clientWords(r.Context(), nil)["documents_text"]
			}
		}
		s.render(w, http.StatusOK, "public_submitted", data)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead.ID, "state": "submitted"})
}
