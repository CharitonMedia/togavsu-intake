package intake

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// A questionnaire is shown one section at a time by pages/steps.js, which finds the
// sections by this markup. Each section of the public one is kept as the visitor leaves it.

func sectionOpen(sc forms.Screen) string {
	return fmt.Sprintf(`<section class="form-step" data-step="%s">`, html.EscapeString(sc.ID))
}

const stepNav = `<div class="step-nav" hidden><p class="step-problem problem" role="alert"></p><button type="button" class="quiet" data-go="back">Back</button> <button type="button" data-go="next">Continue</button></div>`

// fillKnownAnswers puts what the visitor already told the firm into the questions that ask
// for it again. A question they have answered, or left empty on purpose, is not touched.
func fillKnownAnswers(def forms.Form, answers forms.Answers, p leadPayload) {
	set := func(name string, value any, types ...forms.FieldType) {
		// A firm's own form may keep the client's questions apart from a spouse's.
		for _, id := range []string{name, "client." + name} {
			field, ok := def.FieldByID(id)
			if _, answered := answers[id]; !ok || answered {
				continue
			}
			if text, _ := value.(string); field.Type == forms.TypeSelect && !slices.ContainsFunc(field.Options, func(o forms.Option) bool { return o.Value == text }) {
				continue
			}
			for _, t := range types {
				if field.Type == t {
					answers[id] = forms.Answer{Value: value}
				}
			}
		}
	}
	full := strings.TrimSpace(p.First + " " + p.Last)
	for id, value := range map[string]string{"first_name": p.First, "last_name": p.Last, "full_name": full, "referral": p.Referral} {
		if value != "" {
			set(id, value, forms.TypeText)
		}
	}
	if p.Email != "" {
		set("email", p.Email, forms.TypeEmail, forms.TypeText)
	}
	if p.Phone != "" {
		set("phone", showPhone(p.Phone), forms.TypeTel, forms.TypeText)
	}
	if p.DOB != "" {
		set("date_of_birth", p.DOB, forms.TypeDate)
		set("dob", p.DOB, forms.TypeDate)
	}
	if p.Situation != "" {
		set("situation", p.Situation, forms.TypeTextarea, forms.TypeText)
	}
	if p.StreetAddress+p.City+p.Region+p.PostalCode != "" {
		set("address", forms.Address{Line1: p.StreetAddress, City: p.City, State: p.Region, Postal: p.PostalCode}, forms.TypeAddress)
	}
	if p.Phone != "" {
		set("cell_phone", showPhone(p.Phone), forms.TypeTel, forms.TypeText)
	}
	// A form can also ask for each part of the address on its own.
	for id, value := range map[string]string{"address": p.StreetAddress, "address.street": p.StreetAddress, "city": p.City, "address.city": p.City, "state": strings.ToUpper(p.Region), "address.state": strings.ToUpper(p.Region), "zip": p.PostalCode, "address.zip": p.PostalCode} {
		if value != "" {
			set(id, value, forms.TypeText, forms.TypeSelect)
		}
	}
}

// publicSectionSaved answers a section the visitor just left: with what is missing from it,
// or with the page as it now stands and a token good for the next section.
func (s *Server) publicSectionSaved(w http.ResponseWriter, r *http.Request, st modulekit.StepToken, lead leadRow, saved forms.Form, answers forms.Answers) {
	def, _ := publicForm(saved)
	if issues := sectionIssues(def, answers, r); len(issues) > zero {
		s.fail(w, r, unprocessable("Please answer the required questions to continue.", map[string]any{"issues": issues}))
		return
	}
	token, err := s.renewStep(r, st, lead)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	csrf, err := s.csrfFor(r.Context(), token)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) == "" {
		writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead.ID, "state": "sent", "step_token": token, "csrf": csrf})
		return
	}
	// The page reads the lead by the token it will carry from now on.
	next := r.Clone(r.Context())
	next.URL = &url.URL{Path: r.URL.Path, RawQuery: url.Values{"step_token": {token}, "lead": {lead.ID}}.Encode()}
	next, _ = s.withPreview(next)
	page := "questionnaire"
	if lead.Step == stepReview {
		page = "case"
	}
	s.renderPublicStep(w, next, "public_"+page, page, token, csrf)
}

func sectionIssues(def forms.Form, answers forms.Answers, r *http.Request) forms.Issues {
	want := firstNonEmpty(r.PostFormValue("screen"), jsonField(peekBody(r), "screen"))
	for _, track := range def.Tracks {
		for _, screen := range track.Screens {
			if screen.ID == want && forms.Eval(track.When, answers) && forms.Eval(screen.When, answers) {
				return forms.ValidateScreen(screen, answers, forms.AudienceClient)
			}
		}
	}
	return nil
}

// renewStep replaces a token past half its life, so a long questionnaire doesn't run out
// of time while its visitor is still answering.
func (s *Server) renewStep(r *http.Request, st modulekit.StepToken, lead leadRow) (string, error) {
	ttl, err := s.intSetting(r.Context(), "step_token_lifetime_minutes")
	if err != nil {
		return "", err
	}
	if st.ExpiresAt-s.now().Unix() > int64(durationMinutes(ttl).Seconds())/int64(two) {
		return stepString(r), nil
	}
	if previewNonce(r.Context()) != "" {
		return s.renewPreview(r.Context(), lead.ID)
	}
	return s.rotateLead(r.Context(), lead.ID)
}

func (s *Server) renewPreview(ctx context.Context, nonce string) (string, error) {
	token, err := s.issueStep("")
	if err != nil {
		return "", err
	}
	key, err := s.stepKey(ctx)
	if err != nil {
		return "", err
	}
	st, err := modulekit.VerifyStepToken(key, token, s.now())
	if err != nil {
		return "", err
	}
	_, err = s.c.DB.ExecContext(ctx, `UPDATE public_previews SET nonce=$2 WHERE nonce=$1`, nonce, st.Nonce)
	return token, err
}
