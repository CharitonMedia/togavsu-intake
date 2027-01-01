package intake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// Public intake: orientation, triage, booking, payment, questionnaire.
// Step tokens are HMAC tokens from the kit. The lead row is written before payment.
// The consult amount is the firm's setting, never a number from the browser. The slot
// is checked again at payment. Consent stores the terms version, IP and user agent.

type leadRow struct {
	ID        string
	Nonce     sql.NullString
	ContactID sql.NullString
	Source    string
	Step      string
	ConsentV  string
	ConsentIP string
	ConsentUA string
	Amount    sql.NullInt64
	Area      sql.NullString
	Payload   string
	Created   time.Time
}

type leadPayload struct {
	StreetAddress string        `json:"street_address,omitempty"`
	City          string        `json:"city,omitempty"`
	Region        string        `json:"region,omitempty"`
	PostalCode    string        `json:"postal_code,omitempty"`
	Referral      string        `json:"referral_source,omitempty"`
	FormID        string        `json:"form_id,omitempty"`
	Tried         forms.Answers `json:"preview_answers,omitempty"`
	TriedAt       string        `json:"preview_screen,omitempty"`
	DOB           string        `json:"date_of_birth,omitempty"`
	OtherPartyDOB string        `json:"other_party_date_of_birth,omitempty"`
	OtherPartyAt  string        `json:"other_party_address,omitempty"`
	Attorney      string        `json:"attorney_user_id,omitempty"`
	// Article is the code of the website page that sent them here, for the firm's statistics.
	Article    string   `json:"article,omitempty"`
	Nonce      string   `json:"nonce"`
	Track      string   `json:"track"`
	Date       string   `json:"date"`
	Time       string   `json:"time"`
	Format     string   `json:"format"`
	Emergency  bool     `json:"emergency"`
	Paid       bool     `json:"paid"`
	Attempts   int      `json:"attempts"`
	CardTries  int      `json:"card_tries"`
	LastCardOK bool     `json:"last_card_ok"`
	MatterID   string   `json:"matter_id"`
	First      string   `json:"first"`
	Last       string   `json:"last"`
	Email      string   `json:"email"`
	Phone      string   `json:"phone"`
	Situation  string   `json:"situation"`
	Others     []string `json:"others"`
	// Free is set when the firm accepted the case after reading it.
	Free bool `json:"free_consult,omitempty"`
	// Again is the contact of a client who came from the portal to book another visit.
	Again string `json:"again_contact_id,omitempty"`
	// SameDay is the one day the firm approved a same-day visit for.
	SameDay string `json:"same_day,omitempty"`
}

func (s *Server) publicStart(w http.ResponseWriter, r *http.Request) {
	s.publicPage(w, r, "public_start", "orientation")
}

func (s *Server) publicTriage(w http.ResponseWriter, r *http.Request) {
	s.publicPage(w, r, "public_triage", "triage")
}

func (s *Server) publicBooking(w http.ResponseWriter, r *http.Request) {
	s.publicPage(w, r, "public_booking", "booking")
}

func (s *Server) publicPayment(w http.ResponseWriter, r *http.Request) {
	s.publicPage(w, r, "public_payment", "payment")
}

func (s *Server) publicQuestionnaire(w http.ResponseWriter, r *http.Request) {
	s.publicPage(w, r, "public_questionnaire", "questionnaire")
}

func (s *Server) publicPage(w http.ResponseWriter, r *http.Request, tmpl, step string) {
	r = r.WithContext(withPublicStep(r.Context(), r.Header.Get(modulekit.PublicStepHeader)))
	if s.c.DB == nil {
		s.publicClosed(w, r, http.StatusOK)
		return
	}
	r, preview := s.withPreview(r)
	var err error
	if !preview {
		on, err := s.publicOn(r.Context())
		if err != nil || !on {
			s.publicClosed(w, r, http.StatusOK)
			return
		}
		if s.limited(w, r) {
			return
		}
	}
	tok := r.URL.Query().Get("step_token")
	if tok == "" {
		tok, err = s.issueStep("")
	} else {
		_, err = s.readStep(r)
	}
	if err != nil {
		s.fail(w, r, &inputError{Status: http.StatusUnauthorized, Code: "unauthenticated", Msg: "This page expired. Go back to the start and try again."})
		return
	}
	csrf, err := s.csrfFor(r.Context(), tok)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderPublicStep(w, r, tmpl, step, tok, csrf)

}

func (s *Server) publicStep(w http.ResponseWriter, r *http.Request) {
	if !s.publicPost(w, r) {
		return
	}
	tok, err := s.issueStep("")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	csrf, err := s.csrfFor(r.Context(), tok)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"step_token": tok, "csrf": csrf})
}

func (s *Server) publicLead(w http.ResponseWriter, r *http.Request) {
	st, ok := s.publicPostToken(w, r)
	if !ok {
		return
	}
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !truth(m, "consent") {
		s.fail(w, r, unprocessable("Please read the note beside the last box, then check it to continue.", nil))
		return
	}
	stg, err := s.settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	version := stg["terms_version"]
	if version == "" {
		s.fail(w, r, unprocessable("The terms version is required.", nil))
		return
	}
	limit, err := s.intSetting(r.Context(), "situation_length")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len([]rune(str(m, "situation"))) > limit {
		s.fail(w, r, unprocessable("That's a little more than we can take here. Please shorten it. You can tell us the rest when we meet.", nil))
		return
	}
	area := str(m, "practice_area_id")
	if area == "" {
		if area, err = s.unsureArea(r.Context()); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if err := s.validatePublicPracticeArea(r.Context(), area); err != nil {
		s.fail(w, r, err)
		return
	}
	for _, dob := range []struct{ key, whose string }{{"date_of_birth", "your"}, {"other_party_date_of_birth", "their"}} {
		if text := str(m, dob.key); text != "" {
			if day, err := time.Parse(time.DateOnly, text); err != nil || day.After(s.now()) {
				s.fail(w, r, unprocessable("Please check "+dob.whose+" date of birth, or leave it empty.", nil))
				return
			}
		}
	}
	others := othersOf(m)
	party := strings.TrimSpace(str(m, "other_party_name"))
	if party != "" {
		others = append([]string{party}, others...)
	}
	if asks, err := s.asksForParty(r.Context(), area); err != nil {
		s.fail(w, r, err)
		return
	} else if asks && len(others) == zero {
		s.fail(w, r, unprocessable("Please tell us the other person's full name, so we can check for conflicts before we meet.", nil))
		return
	}
	payload := leadPayload{Nonce: st.Nonce, Track: str(m, "track"),
		StreetAddress: str(m, "street_address"), City: str(m, "city"), Region: str(m, "region"), PostalCode: str(m, "postal_code"), Referral: firstNonEmpty(str(m, "referral_other"), str(m, "referral_source")), DOB: str(m, "date_of_birth"), OtherPartyDOB: str(m, "other_party_date_of_birth"), OtherPartyAt: str(m, "other_party_address"),
		First: firstNonEmpty(str(m, "given_name"), str(m, "first_name")), Last: firstNonEmpty(str(m, "family_name"), str(m, "last_name")),
		Email: strings.ToLower(str(m, "email")), Phone: str(m, "phone"), Situation: str(m, "situation"), Emergency: truth(m, "emergency"),
		Others: others, Again: s.anotherVisitContact(r.Context(), str(m, "again")), Article: s.articleOf(r.Context(), str(m, "article"))}
	if err := s.checkPublicContact(r.Context(), &payload); err != nil {
		s.fail(w, r, err)
		return
	}
	review, err := s.reviewAreaFor(r.Context(), area)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	step, nextPage := "lead", "booking"
	if review != nil {
		step, nextPage, payload.Emergency = stepReview, "case", false
	}
	if preview := previewNonce(r.Context()); preview != "" {
		if err := s.savePreview(r.Context(), preview, step, area, payload); err != nil {
			s.fail(w, r, err)
			return
		}
		s.previewNext(w, r, nextPage)
		return
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := s.correctLead(r, st, str(m, "lead_id"), version, area, string(payloadJSON), review != nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if id != "" {
		s.leadRecorded(w, r, id, nextPage)
		return
	}
	id = newID()
	_, err = s.c.DB.ExecContext(r.Context(), `WITH born AS (INSERT INTO continuation_births(workflow_key) VALUES ('public:' || $1)) INSERT INTO leads (id,nonce,source,step_reached,consent_version,consent_ip,consent_user_agent,practice_area_id,payload_json,created_at,updated_at)
 VALUES ($1,$2,'public',$9,$3,$4,$5,NULLIF($6,''),$7,$8,$8)`, id, st.Nonce, version, clientIP(r), r.UserAgent(), area, string(payloadJSON), s.now(), step)
	if err == nil && review != nil {
		err = s.startReview(r.Context(), id, review)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.writeEvent(r.Context(), "", id+":lead", "intake.lead_recorded", "", "Public intake lead recorded"); err != nil {
		s.fail(w, r, err)
		return
	}
	if str(m, "lead_id") == "" {
		s.tellStatistics(r.Context(), statisticsStart, payload.Article, zero)
	}
	s.leadRecorded(w, r, id, nextPage)
}

// correctLead keeps one lead for a visitor who changes their details before paying. Once a
// payment has been tried, or the firm approved a same-day visit, those details stay with it: a changed visit is a new lead, and
// gives up the time the first one held. So is a visit whose case the firm reads first.
func (s *Server) correctLead(r *http.Request, st modulekit.StepToken, id, version, area, payload string, readFirst bool) (string, error) {
	if id == "" {
		return "", nil
	}
	lead, err := s.loadLead(r.Context(), id)
	if err != nil {
		return "", err
	}
	if err := s.bindStep(st, lead); err != nil {
		return "", err
	}
	var charged, tried bool
	key := "public:" + id
	if err := s.c.DB.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM bookings WHERE lead_id=$1) OR EXISTS(SELECT 1 FROM card_intents WHERE workflow_key=$2 AND COALESCE(NULLIF(result_json,'')::jsonb->>'status','')<>'declined' AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=card_intents.intent_id)),
		EXISTS(SELECT 1 FROM retry_workflows WHERE workflow_key=$2) OR EXISTS(SELECT 1 FROM same_day_requests WHERE lead_id=$1 AND state='accepted')`, id, key).Scan(&charged, &tried); err != nil {
		return "", err
	}
	if charged {
		return "", conflictErr("payment_continuation_pending", "This visit is already being finished with the details you gave first. Retry the payment step; do not pay again.", nil)
	}
	if tried || readFirst || withFirm(lead.Step) {
		return "", s.releaseSlot(r.Context(), id)
	}
	res, err := s.c.DB.ExecContext(r.Context(), `UPDATE leads SET consent_version=$2,consent_ip=$3,consent_user_agent=$4,practice_area_id=NULLIF($5,''),payload_json=$6,updated_at=$7 WHERE id=$1 AND step_reached IN ('lead','booking')`, id, version, clientIP(r), r.UserAgent(), area, payload, s.now())
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n == int64(zero) {
		return "", errors.Join(err, conflictErr("step_claimed", "This booking is already being processed.", nil))
	}
	return id, nil
}

// leadRecorded answers a recorded lead with the token for its next step.
func (s *Server) leadRecorded(w http.ResponseWriter, r *http.Request, id, nextPage string) {
	next, err := s.rotateLead(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	csrf, err := s.csrfFor(r.Context(), next)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		s.publicRedirect(w, r, nextPage, id, next)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"lead_id": id, "step_token": next, "csrf": csrf, "recorded_before_payment": true, "next": nextPage})
}

func (s *Server) publicBook(w http.ResponseWriter, r *http.Request) {
	st, ok := s.publicPostToken(w, r)
	if !ok {
		return
	}
	if _, err := s.firmZone(r.Context(), ""); err != nil {
		s.fail(w, r, publicBookingPending())
		return
	}
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if previewNonce(r.Context()) != "" {
		s.previewBook(w, r, m)
		return
	}
	lead, err := s.leadForStep(r, str(m, "lead_id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.bindStep(st, lead); err != nil {
		s.fail(w, r, err)
		return
	}
	key := "public:" + lead.ID
	if err := s.claimCall(r.Context(), key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer func() {
		if err := s.releaseCall(context.WithoutCancel(r.Context()), key); err != nil {
			s.c.Log.Print("public intake claim release failed")
		}
	}()
	lead, err = s.loadLead(r.Context(), lead.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.bindStep(st, lead); err != nil {
		s.fail(w, r, err)
		return
	}

	if withFirm(lead.Step) {
		s.fail(w, r, unprocessable("The firm reads your case before it sets a time.", nil))
		return
	}
	if lead.Step != "lead" && lead.Step != "booking" {
		s.fail(w, r, conflictErr("step_claimed", "This booking is already being processed.", nil))
		return
	}
	var cardStarted bool
	if err := s.c.DB.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM card_intents WHERE workflow_key=$1 AND COALESCE(NULLIF(result_json,'')::jsonb->>'status','') NOT IN ('approved','declined') AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=card_intents.intent_id))`, key).Scan(&cardStarted); err != nil {
		s.fail(w, r, err)
		return
	}
	if cardStarted {
		s.fail(w, r, conflictErr("payment_pending", "Recover the original card attempt before changing the booking.", nil))
		return
	}
	var booked bool
	if err := s.c.DB.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM bookings WHERE lead_id=$1)`, lead.ID).Scan(&booked); err != nil {
		s.fail(w, r, err)
		return
	}
	if booked {
		s.fail(w, r, conflictErr("payment_continuation_pending", "This consult is already on the calendar. Retry the payment step to finish intake; do not pay again.", nil))
		return
	}
	date, clock, format := str(m, "date"), str(m, "time"), str(m, "format")
	if at := str(m, "starts_at"); at != "" {
		date, clock, err = s.civilClock(r.Context(), "", at)
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	var p leadPayload
	if err := json.Unmarshal([]byte(lead.Payload), &p); err != nil {
		s.fail(w, r, err)
		return
	}
	prev := p.Track
	if track := str(m, "track"); track != "" {
		p.Track = track
	}
	p.Date, p.Time, p.Format, p.Emergency = date, clock, format, truth(m, "emergency") && !p.Free
	p.Format, p.Attorney, err = s.bookingChoice(r.Context(), "", date, format, str(m, "attorney_user_id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}

	if area := str(m, "practice_area_id"); area != "" && area != areaOf(lead) {
		s.fail(w, r, unprocessable("The practice area is fixed on the lead.", nil))
		return
	}
	if err := s.freeDay(r.Context(), p); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.holdCheckedSlot(s.withApprovedDay(r.Context(), p), lead.ID, "", date, clock, p.Format, p.Emergency, p.Attorney, lead.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	if prev != "" && p.Track != "" && prev != p.Track {
		if err := s.writeEvent(r.Context(), "", lead.ID+":track:"+newID(), "intake.lead_recorded", "", "Track changed after booking"); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	res, err := s.c.DB.ExecContext(r.Context(), `UPDATE leads SET step_reached='booking',payload_json=$2,updated_at=$3 WHERE id=$1 AND paid=false AND step_reached IN ('lead','booking')`, lead.ID, string(raw), s.now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if n == int64(zero) {
		s.fail(w, r, conflictErr("step_claimed", "This booking is already being processed.", nil))
		return
	}
	nextPage, bookedNow := "payment", map[string]any(nil)
	if wantsPage(r) != "" {
		fees, err := s.publicFees(r.Context(), p)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !fees.Enabled {
			lead, err = s.loadLead(r.Context(), lead.ID)
			if err == nil {
				bookedNow, err = s.payPublic(r.Context(), lead, p, map[string]any{})
			}
			if err != nil {
				s.fail(w, r, err)
				return
			}
			nextPage = "questionnaire"
		}
	}
	next, err := s.rotateLead(r.Context(), lead.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	csrf, err := s.csrfFor(r.Context(), next)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		if nextPage == "questionnaire" {
			s.publicBooked(w, r, lead.ID, next, bookedNow)
			return
		}
		s.publicRedirect(w, r, nextPage, lead.ID, next)
		return
	}
	// Someone booking for the client, such as an AI agent, can hand them this page to pay on.
	payURL := "/p/intake/payment?" + url.Values{"lead": {lead.ID}, "step_token": {next}}.Encode()
	if host := firmHost(r); host != "" {
		payURL = "https://" + host + payURL
	}
	writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead.ID, "step_token": next, "csrf": csrf, "date": date, "time": clock, "format": format, "pay_url": payURL})
}

func (s *Server) publicPay(w http.ResponseWriter, r *http.Request) {
	st, ok := s.publicPostToken(w, r)
	if !ok {
		return
	}
	if previewNonce(r.Context()) != "" {
		s.previewPay(w, r)
		return
	}
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if str(m, "method") == "card" {
		if _, known := num(m, "amount_cents"); !known {
			s.fail(w, r, missingQuote("amount_cents"))
			return
		}
	}
	lead, err := s.leadForStep(r, str(m, "lead_id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.bindStep(st, lead); err != nil {
		s.fail(w, r, err)
		return
	}
	key := "public:" + lead.ID
	if err := s.claimCall(r.Context(), key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer func() {
		if err := s.releaseCall(context.WithoutCancel(r.Context()), key); err != nil {
			s.c.Log.Print("public intake claim release failed")
		}
	}()
	lead, err = s.loadLead(r.Context(), lead.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.bindStep(st, lead); err != nil {
		s.fail(w, r, err)
		return
	}

	if lead.ConsentV == "" {
		s.fail(w, r, unprocessable("Please read the note beside the last box, then check it to continue.", nil))
		return
	}
	var p leadPayload
	if err := json.Unmarshal([]byte(lead.Payload), &p); err != nil {
		s.fail(w, r, err)
		return
	}
	if p.Paid {
		if _, known := num(m, "amount_cents"); !known {
			s.fail(w, r, missingQuote("amount_cents"))
			return
		}
	}
	if lead.Step == "booked" || lead.Step == "paid" {
		followup := s.publicBookingFollowup(r.Context(), lead, p)
		if wantsPage(r) != "" {
			s.publicBooked(w, r, lead.ID, stepString(r), followup)
			return
		}
		for k, v := range map[string]any{"lead_id": lead.ID, "matter_id": p.MatterID, "paid": p.Paid, "replayed": true} {
			followup[k] = v
		}
		writeJSON(w, http.StatusOK, followup)
		return
	}
	ctx := r.Context()
	if wantsPage(r) != "" {
		ctx = context.WithValue(ctx, publicBrowserKey{}, true)
	}
	out, err := s.payPublic(ctx, lead, p, m)
	if wantsPage(r) != "" && (isCode(err, "consult_fee_unset") || isCode(err, "consult_fee_off")) {
		out, err = s.payPublic(context.WithValue(ctx, publicFeeDueKey{}, true), lead, p, map[string]any{})
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		s.publicBooked(w, r, lead.ID, stepString(r), out)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) payPublic(ctx context.Context, lead leadRow, p leadPayload, m map[string]any) (out map[string]any, resultErr error) {
	key := "public:" + lead.ID
	approved := false
	defer func() {
		if resultErr == nil {
			return
		}
		cleanupCtx := withoutPublicStep(context.WithoutCancel(ctx))
		_, resetErr := s.c.DB.ExecContext(cleanupCtx, `UPDATE leads SET step_reached='booking' WHERE id=$1 AND step_reached='processing'`, lead.ID)
		resultErr = errors.Join(resultErr, resetErr)
		savedApproval, lookupErr := s.cardApproved(cleanupCtx, key)
		if lookupErr != nil {
			s.c.Log.Print("intake: approval lookup failed")
		}
		if approved || savedApproval {
			if err := s.notifyApprovedContinuation(cleanupCtx, key); err != nil {
				s.c.Log.Print("intake: approved continuation notification failed; outage watch will retry")
			}
			if !isInputCode(resultErr, "idempotency_conflict") {
				resultErr = conflictErr("payment_continuation_pending", "The card was approved, but intake is incomplete. Choose an available booking or retry; do not pay again.", nil)
			}
		}
		if isInputCode(resultErr, "idempotency_conflict") {
			message := "Your details have changed. Contact the firm to finish your intake."
			if approved || savedApproval {
				message = "Your card was approved, but your details have changed. Contact the firm to finish your intake; do not pay again."
			}
			resultErr = conflictErr("idempotency_conflict", message, nil)
		}
	}()
	if _, err := s.firmZone(ctx, ""); err != nil {
		return nil, publicBookingPending()
	}
	identity := phoneRequest{First: p.First, Last: p.Last, Email: p.Email, Phone: p.Phone, PracticeAreaID: areaOf(lead), Situation: p.Situation, Others: p.Others}
	legacyIdentity := identity
	legacyIdentity.Emergency = true // The only booking bit in the old public workflow.
	if err := s.bindWorkflow(ctx, key, "module:"+ID, identity, legacyIdentity); err != nil {
		return nil, err
	}
	if err := s.prepareContinuation(ctx, "", key); err != nil {
		return nil, err
	}
	terms, hadTerms, err := s.loadTerms(ctx, key)
	if err != nil {
		return nil, err
	}
	var fee int
	var provider, storedReceipt string
	err = s.c.DB.QueryRowContext(ctx, `SELECT amount_cents,provider_module_id,result_json FROM card_intents WHERE workflow_key=$1 AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=card_intents.intent_id AND r.code IN ('consult_fee_off','consult_fee_unset','consult_fee_changed')) AND NOT EXISTS(SELECT 1 FROM card_fee_resets f WHERE f.intent_id=card_intents.intent_id)`, key).Scan(&fee, &provider, &storedReceipt)
	hadCard := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	feesEnabled := true
	feeDue, _ := ctx.Value(publicFeeDueKey{}).(bool)
	if hadTerms {
		fee = terms.Fee
		feesEnabled = terms.Method != "none"
	} else if !hadCard {
		fees, feeErr := s.publicFees(ctx, p)
		if feeErr != nil {
			return nil, feeErr
		}
		feesEnabled = fees.Enabled
		err = nil
		if fees.Enabled {
			fee, err = fees.amount(p.Emergency)
		}
		if err != nil {
			browser, _ := ctx.Value(publicBrowserKey{}).(bool)
			if browser && isInputCode(err, "consult_fee_unset") {
				feeDue = true
			} else {
				return nil, err
			}
		}
	}
	if feeDue {
		fee, provider = zero, ""
	}
	if a := str(m, "practice_area_id"); a != "" && a != areaOf(lead) {
		return nil, unprocessable("The practice area is fixed on the lead.", nil)
	}
	method := str(m, "method")
	if hadTerms {
		provider = terms.Provider
	} else if !hadCard {
		if feesEnabled && !feeDue {
			provider, _ = s.cardProcessor(ctx, "")
		}
	}
	quoted, known := num(m, "amount_cents")
	freshTerms := !hadTerms && !hadCard
	cardPayment := provider != "" || (method == "card" && freshTerms)
	if !feeDue && (cardPayment || (feesEnabled && known && freshTerms)) {
		if !known {
			return nil, missingQuote("amount_cents")
		}
		if err := s.checkCardQuote(ctx, "", key, p.Emergency, quoted, &fee); err != nil {
			return nil, err
		}
	}
	if method != "" && method != "card" {
		return nil, unprocessable("Public intake accepts card only. Staff can record other arrangements.", nil)
	}
	if feesEnabled && !feeDue && provider == "" && method == "card" {
		return nil, unprocessable("Card payments need a payment processor. Please contact the firm.", nil)
	}
	if storedReceipt != "" {
		var receipt modulekit.ProcessorPaymentResult
		if err := json.Unmarshal([]byte(storedReceipt), &receipt); err != nil {
			return nil, err
		}
		approved = receipt.Status == "approved"
	}
	if p.MatterID != "" {
		if err := s.matterVisible(ctx, "", p.MatterID); err != nil {
			return nil, err
		}
	}
	// A durable booking means the event is already confirmed; finishing the
	// remaining audit work replays that same event rather than reserving a new slot.
	var booked bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bookings WHERE lead_id=$1)`, lead.ID).Scan(&booked); err != nil {
		return nil, err
	}
	if !booked {
		p.Format, p.Attorney, err = s.bookingChoice(ctx, "", p.Date, p.Format, p.Attorney)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		if _, err = s.c.DB.ExecContext(ctx, `UPDATE leads SET payload_json=$2 WHERE id=$1`, lead.ID, string(raw)); err != nil {
			return nil, err
		}
		if err := s.freeDay(ctx, p); err != nil {
			return nil, err
		}
		slotCtx := s.withApprovedDay(ctx, p)
		if approved {
			// A card approved just before midnight still gets the time it paid for.
			slotCtx = withToday(ctx)
		}
		if err := s.holdCheckedSlot(slotCtx, lead.ID, "", p.Date, p.Time, p.Format, p.Emergency, p.Attorney, lead.ID); err != nil {
			return nil, err
		}
	}

	var claimed string
	err = s.c.DB.QueryRowContext(ctx, `UPDATE leads SET step_reached='processing',amount_cents=$2,updated_at=$3 WHERE id=$1 AND paid=false AND step_reached IN ('booking','processing') RETURNING id`, lead.ID, fee, s.now()).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, conflictErr("step_claimed", "This booking is already being processed.", nil)
	}
	if err != nil {
		return nil, err
	}
	method = "unpaid"
	if !feesEnabled {
		method = "none"
	}
	if provider != "" {
		method = "card"
	}
	terms, err = s.saveTerms(ctx, "", key, method, provider, fee)
	if err != nil {
		return nil, err
	}
	method, provider, fee = terms.Method, terms.Provider, terms.Fee
	attempt := ""
	if provider != "" {
		identity := phoneRequest{IdempotencyKey: key, First: p.First, Last: p.Last, Email: p.Email, Phone: p.Phone, PracticeAreaID: areaOf(lead), Situation: p.Situation, Method: "card", AmountCents: fee, Others: p.Others}
		digest, err := cardDigest(identity)
		if err != nil {
			return nil, err
		}
		identity.Date, identity.Time, identity.Format, identity.Emergency = p.Date, p.Time, p.Format, p.Emergency
		legacyDigest, err := legacyCardDigest(identity)
		if err != nil {
			return nil, err
		}
		attempt = newID()
		if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO card_attempts(id,lead_id,attempted_at) VALUES ($1,$2,$3)`, attempt, lead.ID, s.now()); err != nil {
			return nil, err
		}
		receipt, err := s.authorizeCard(ctx, "", key, provider, digest, firstNonEmpty(str(m, "payment_token"), str(m, "token")), fee, chargeTerms{FeeType: lawPayFeeType(p.Emergency)}, legacyDigest)
		if err != nil {
			return nil, err
		}
		if receipt.Status == "declined" {
			approved = false
			return nil, &inputError{Status: http.StatusPaymentRequired, Code: "card_declined", Msg: "Your card wasn't approved. Please call us and we'll work it out with you."}
		}
		if receipt.Status != "approved" {
			return nil, conflictErr("payment_pending", "The processor is confirming this card attempt. Retry with the same key; do not pay again.", nil)
		}
		approved = true
		method = "card"
	}
	out, resultErr = s.finishPublic(ctx, lead, p, method, provider, fee)
	if resultErr == nil && approved {
		// Success means the approved payment and the booking both completed.
		if _, err := s.c.DB.ExecContext(ctx, `UPDATE card_attempts SET succeeded_at=$2 WHERE id=$1`, attempt, s.now()); err != nil {
			s.c.Log.Print("intake: completed card attempt update failed")
		}
	}
	return out, resultErr
}

// openPublicMatter opens a visitor's contact and matter, or finds the ones an earlier try
// opened, and answers the contact.
func (s *Server) openPublicMatter(ctx context.Context, lead leadRow, p *leadPayload) (string, error) {
	phone, err := normalizeE164(p.Phone)
	if err != nil {
		return "", err
	}
	opened, err := s.openingDate(ctx, "", "public:"+lead.ID)
	if err != nil {
		return "", err
	}
	contact, returning, err := s.publicContact(ctx, lead, *p)
	if err != nil {
		return "", err
	}
	if !returning {
		if err := s.saveContactDetails(ctx, lead, *p, contact, phone); err != nil {
			return "", err
		}
	}
	matter, err := s.createMatter(ctx, "", lead.ID+":matter", strings.TrimSpace(p.First+" "+p.Last), areaOf(lead), opened)
	if err != nil {
		return "", err
	}
	p.MatterID = matter.ID
	resumePayload, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE leads SET matter_id=$2,contact_id=$3,payload_json=$4 WHERE id=$1`, lead.ID, matter.ID, contact, string(resumePayload)); err != nil {
		return "", err
	}
	if err := s.createParty(ctx, "", lead.ID+":party", matter.ID, contact); err != nil {
		return "", err
	}
	if returning {
		if err := s.createNote(ctx, "", lead.ID+":returning", matter.ID, "Returning client", returningNote(*p, phone)); err != nil {
			return "", err
		}
	}
	if p.Referral != "" {
		if err := s.createNote(ctx, "", lead.ID+":referral", matter.ID, "Intake referral", "How the client heard about the firm: "+p.Referral); err != nil {
			return "", err
		}
	}
	return contact, nil
}

// publicConflicts runs the conflict check on a visitor's matter, or answers the one staff
// read before they accepted the case.
func (s *Server) publicConflicts(ctx context.Context, lead leadRow, p leadPayload) ([]any, error) {
	if !p.Free {
		return s.conflictPeople(ctx, "", p.MatterID, lead.ID, append([]string{p.First + " " + p.Last}, p.Others...), p.DOB, p.OtherPartyDOB)
	}
	c, err := s.loadReview(ctx, lead.ID)
	if err != nil {
		return nil, err
	}
	hits := []any{}
	return hits, json.Unmarshal(c.Conflicts, &hits)
}

func (s *Server) finishPublic(ctx context.Context, lead leadRow, p leadPayload, method, proc string, fee int) (map[string]any, error) {
	terms, err := s.saveTerms(ctx, "", "public:"+lead.ID, method, proc, fee)
	if err != nil {
		return nil, err
	}
	method, fee = terms.Method, terms.Fee
	// A case the firm accepted has all this from then. The core forgets a request's key
	// long before a link to pick a time runs out, so it can't be asked for again here.
	contact := lead.ContactID.String
	opened, err := s.openedForToday(ctx, lead.ID)
	if err != nil {
		return nil, err
	}
	if !p.Free && !opened {
		if contact, err = s.openPublicMatter(ctx, lead, &p); err != nil {
			return nil, err
		}
	}

	var paymentID string
	if method == "card" {
		if proc == coreLawPay {
			paymentID, err = s.recordLawPayCard(ctx, "", "public:"+lead.ID, contact, p.MatterID, fee)
		} else {
			paymentID, err = s.recordPublicCard(ctx, "public:"+lead.ID, contact, p.MatterID, fee)
		}
		if err != nil {
			return nil, err
		}
	}
	// A confirmed booking's times are authoritative while finishing audit work.
	// Rebooking before confirmation still uses publicCalendarEvent's saved create
	// and a fresh move key, preserving its existing recovery/ownership rules.
	var start time.Time
	var dur int
	err = s.c.DB.QueryRowContext(ctx, `SELECT starts_at,duration_minutes FROM bookings WHERE lead_id=$1`, lead.ID).Scan(&start, &dur)
	if err == sql.ErrNoRows {
		start, dur, err = s.slotInstant(ctx, "", p.Date, p.Time, p.Emergency)
	}
	if err != nil {
		return nil, err
	}
	eventID, err := s.publicCalendarEvent(ctx, lead.ID, start, start.Add(durationMinutes(dur)), p.Format, p.Attorney)
	if err != nil {
		return nil, err
	}
	var videoJoin, videoMessage string
	if p.Format == "video" {
		videoJoin, videoMessage, err = s.directVideoLink(ctx, lead.ID, "", eventID, start, dur)
		if err != nil {
			return nil, err
		}
	}
	if err := s.insertBooking(ctx, lead.ID, "", p.MatterID, eventID, p.Format, start, dur); err != nil {
		return nil, err
	}
	hits, err := s.publicConflicts(ctx, lead, p)
	if err != nil {
		return nil, err
	}
	hitsRaw, err := json.Marshal(map[string]any{"names": append([]string{p.First + " " + p.Last}, p.Others...), "hits": hits})
	if err != nil {
		return nil, err
	}
	summary := "Public intake booked; consult fee due"
	if method == "card" {
		summary = "Public intake booked; consult fee paid"
	}
	if err := s.writeEvent(ctx, "", lead.ID+":booked", "intake.lead_recorded", p.MatterID, summary); err != nil {
		return nil, err
	}
	p.Paid = method == "card"
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	step, feeStatus := "booked", "fee due"
	if method == "none" {
		feeStatus = "off"
	}
	if p.Paid {
		step, feeStatus = "paid", "paid"
	}
	if method == "unpaid" {
		if err := s.alertPublicFeeDue(ctx, lead.ID); err != nil {
			s.c.Log.Print("intake: fee due notification failed; booking saved")
		}
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE leads SET contact_id=$2,matter_id=$3,step_reached=$7,payload_json=$4,conflict_hits_json=$5,fee_status=$8,paid=$9,updated_at=$6 WHERE id=$1`, lead.ID, contact, p.MatterID, string(raw), string(hitsRaw), s.now(), step, feeStatus, p.Paid); err != nil {
		return nil, err
	}
	if p.Paid && fee > zero && lead.Step != "paid" {
		s.tellStatistics(ctx, statisticsBooked, p.Article, fee)
	}

	if err := s.releaseSlot(ctx, lead.ID); err != nil {
		s.c.Log.Print("intake: completed booking slot release failed")
	}
	lead.ContactID = sql.NullString{String: contact, Valid: true}
	out := s.publicBookingFollowup(ctx, lead, p)
	for k, v := range map[string]any{"lead_id": lead.ID, "matter_id": p.MatterID, "contact_id": contact, "paid": p.Paid, "fee_status": feeStatus, "amount_cents": fee, "payment_method": method, "payment_id": paymentID, "video_join_url": videoJoin, "video_message": videoMessage} {
		out[k] = v
	}
	return out, nil
}

func (s *Server) publicSlots(w http.ResponseWriter, r *http.Request) {
	if s.c.DB == nil {
		writeJSON(w, http.StatusOK, map[string]any{"slots": []slot{}})
		return
	}
	if s.limited(w, r) {
		return
	}
	if !s.tokenOK(r) {
		s.fail(w, r, &inputError{Status: http.StatusUnauthorized, Code: "unauthenticated", Msg: "This page expired. Go back to the start and try again."})
		return
	}
	ctx := r.Context()
	if step := r.Header.Get(modulekit.PublicStepHeader); step != "" {
		ctx = withPublicStep(ctx, step)
	}
	if _, err := s.firmZone(ctx, ""); err != nil {
		s.fail(w, r, publicBookingPending())
		return
	}
	q := r.URL.Query()
	urgent := q.Get("emergency") == "true" || q.Get("emergency") == "1"
	// A visitor who names no attorney sees the times the pages show.
	var slots []slot
	var heldToday bool
	var err error
	if attorney := q.Get("attorney_user_id"); attorney != "" {
		slots, err = s.offerSlots(ctx, "", urgent, attorney, q.Get("format"))
	} else {
		slots, heldToday, err = s.visitorSlots(ctx, urgent, q.Get("format"), false)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	loc := s.location(ctx, "")
	writeJSON(w, http.StatusOK, map[string]any{"time_zone": loc.String(), "slots": slots, "ask_for_today": heldToday})
}

func (s *Server) publicOn(ctx context.Context) (bool, error) {
	return s.boolSetting(ctx, "public_flow_enabled")
}

func (s *Server) publicPost(w http.ResponseWriter, r *http.Request) bool {
	if s.c.DB == nil {
		s.fail(w, r, &inputError{Status: http.StatusUnauthorized, Code: "unauthenticated", Msg: "This page expired. Go back to the start and try again."})
		return false
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		// The step token may be a form field; the preview check below reads it.
		_ = r.ParseForm()
	}
	marked, preview := s.withPreview(r)
	if preview {
		*r = *marked
	} else {
		on, err := s.publicOn(r.Context())
		if err != nil || !on {
			s.fail(w, r, &inputError{Status: http.StatusForbidden, Code: "public_off", Msg: "We aren't booking online right now. Please call us and we'll find a time together."})
			return false
		}
		if s.limited(w, r) {
			return false
		}
	}
	if !s.csrfOK(w, r) {
		return false
	}
	if step := r.Header.Get(modulekit.PublicStepHeader); step != "" {
		*r = *r.WithContext(withPublicStep(r.Context(), step))
	}
	return true
}

func (s *Server) publicPostToken(w http.ResponseWriter, r *http.Request) (modulekit.StepToken, bool) {
	if !s.publicPost(w, r) {
		return modulekit.StepToken{}, false
	}
	st, err := s.readStep(r)
	if err != nil {
		s.fail(w, r, &inputError{Status: http.StatusUnauthorized, Code: "unauthenticated", Msg: "This page expired. Go back to the start and try again."})
		return modulekit.StepToken{}, false
	}
	return st, true
}

func (s *Server) tokenOK(r *http.Request) bool {
	_, err := s.readStep(r)
	return err == nil
}

func (s *Server) readStep(r *http.Request) (modulekit.StepToken, error) {
	// The core overwrites X-Togavsu-Public-Step with a key this module cannot verify.
	// The token this module issued is the one in the query or the JSON body.
	var candidates []string
	if tok := r.URL.Query().Get("step_token"); tok != "" {
		candidates = append(candidates, tok)
	}
	raw := peekBody(r)
	if tok := jsonField(raw, "step_token"); tok != "" {
		candidates = append(candidates, tok)
	}
	if r.Form != nil {
		if tok := r.FormValue("step_token"); tok != "" {
			candidates = append(candidates, tok)
		}
	}
	// Skip X-Togavsu-Public-Step: the core signs it with a key modules cannot verify.
	var last error = errNoViewer
	for _, tok := range candidates {
		key, err := s.stepKey(r.Context())
		if err != nil {
			return modulekit.StepToken{}, err
		}
		st, err := modulekit.VerifyStepToken(key, tok, s.now())
		if err == nil {
			return st, nil
		}
		last = err
	}
	return modulekit.StepToken{}, last
}

func peekBody(r *http.Request) []byte {
	if r.Body == nil || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, int64(mbBytes)))
	if err != nil {
		return nil
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	return b
}

func jsonField(raw []byte, key string) string {
	if len(raw) == zero || raw[zero] != '{' {
		return ""
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return ""
	}
	return str(m, key)
}

func othersOf(m map[string]any) []string {
	var others []string
	switch raw := m["others"].(type) {
	case string:
		if strings.TrimSpace(raw) != "" {
			others = append(others, strings.TrimSpace(raw))
		}
	case []any:
		for _, item := range raw {
			switch p := item.(type) {
			case string:
				if strings.TrimSpace(p) != "" {
					others = append(others, strings.TrimSpace(p))
				}
			case map[string]any:
				if name := personName(p); name != "" {
					others = append(others, name)
				}
			}
		}
	}
	return others
}

func (s *Server) leadForStep(r *http.Request, id string) (leadRow, error) {
	if nonce := previewNonce(r.Context()); nonce != "" {
		return s.previewLead(r.Context(), nonce)
	}
	if id != "" {
		return s.loadLead(r.Context(), id)
	}
	st, err := s.readStep(r)
	if err != nil || st.Nonce == "" {
		return leadRow{}, &inputError{Status: http.StatusUnauthorized, Code: "unauthenticated", Msg: "This page expired. Go back to the start and try again."}
	}
	return s.leadByNonce(r.Context(), st.Nonce)
}

func (s *Server) leadByNonce(ctx context.Context, nonce string) (leadRow, error) {
	if nonce == "" {
		return leadRow{}, unprocessable("record the lead before booking", nil)
	}
	var row leadRow
	err := s.c.DB.QueryRowContext(ctx, `SELECT id, nonce, contact_id, source, step_reached, consent_version, consent_ip, consent_user_agent, amount_cents, practice_area_id, payload_json, created_at
		FROM leads WHERE nonce = $1`, nonce).Scan(
		&row.ID, &row.Nonce, &row.ContactID, &row.Source, &row.Step, &row.ConsentV, &row.ConsentIP, &row.ConsentUA, &row.Amount, &row.Area, &row.Payload, &row.Created)
	if err == sql.ErrNoRows {
		return leadRow{}, unprocessable("record the lead before booking", nil)
	}
	return row, err
}

func stepString(r *http.Request) string {
	if tok := r.URL.Query().Get("step_token"); tok != "" {
		return tok
	}
	if tok := jsonField(peekBody(r), "step_token"); tok != "" {
		return tok
	}
	return r.FormValue("step_token")
}

func (s *Server) csrfFor(ctx context.Context, tok string) (string, error) {
	key, err := s.stepKey(ctx)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("csrf:" + ID + ":" + tok))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (s *Server) csrfOK(w http.ResponseWriter, r *http.Request) bool {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		if err := r.ParseForm(); err != nil {
			s.fail(w, r, err)
			return false
		}
	}
	submitted := jsonField(peekBody(r), "csrf")
	if submitted == "" {
		submitted = firstNonEmpty(r.FormValue("module_csrf"), r.FormValue("csrf"))
	}
	expected, err := s.csrfFor(r.Context(), stepString(r))
	if err != nil {
		s.fail(w, r, err)
		return false
	}
	if stepString(r) == "" || !hmac.Equal([]byte(expected), []byte(submitted)) {
		s.fail(w, r, &inputError{Status: http.StatusForbidden, Code: "csrf_required", Msg: "This page expired. Go back to the start and try again."})
		return false
	}
	return true
}

func (s *Server) limited(w http.ResponseWriter, r *http.Request) bool {
	if s.c.DB == nil {
		return false
	}
	limit, err := s.intSetting(r.Context(), "public_rate_per_minute")
	if err != nil || limit < one {
		s.fail(w, r, unprocessable("Public rate limit is unavailable.", nil))
		return true
	}
	tx, err := s.c.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, r, err)
		return true
	}
	defer tx.Rollback()
	ip := clientIP(r)
	window := s.now().Add(-durationMinutes(one))
	if _, err := tx.ExecContext(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1))`, "intake-rate:"+ip); err != nil {
		s.fail(w, r, err)
		return true
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM public_rate_hits WHERE hit_at<$1`, window); err != nil {
		s.fail(w, r, err)
		return true
	}
	var n int
	if err := tx.QueryRowContext(r.Context(), `SELECT count(*) FROM public_rate_hits WHERE ip=$1 AND hit_at>=$2`, ip, window).Scan(&n); err != nil {
		s.fail(w, r, err)
		return true
	}
	if n >= limit {
		s.fail(w, r, &inputError{Status: http.StatusTooManyRequests, Code: "rate_limited", Msg: "Too many requests were sent. Wait a minute, then try again."})
		return true
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO public_rate_hits (id,ip,hit_at) VALUES ($1,$2,$3)`, newID(), ip, s.now()); err != nil {
		s.fail(w, r, err)
		return true
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return true
	}
	return false
}

func (s *Server) bindStep(st modulekit.StepToken, lead leadRow) error {
	if !lead.Nonce.Valid || lead.Nonce.String == "" || st.Nonce != lead.Nonce.String {
		return &inputError{Status: http.StatusUnauthorized, Code: "unauthenticated", Msg: "This page expired. Go back to the start and try again."}
	}
	return nil
}

func (s *Server) bindToken(r *http.Request, lead leadRow) error {
	st, err := s.readStep(r)
	if err != nil {
		return &inputError{Status: http.StatusUnauthorized, Code: "unauthenticated", Msg: "This page expired. Go back to the start and try again."}
	}
	return s.bindStep(st, lead)
}

func (s *Server) loadLead(ctx context.Context, id string) (leadRow, error) {
	if id == "" {
		return leadRow{}, unprocessable("record the lead before payment", nil)
	}
	var row leadRow
	err := s.c.DB.QueryRowContext(ctx, `SELECT id, nonce, contact_id, source, step_reached, consent_version, consent_ip, consent_user_agent, amount_cents, practice_area_id, payload_json, created_at
		FROM leads WHERE id = $1`, id).Scan(&row.ID, &row.Nonce, &row.ContactID, &row.Source, &row.Step, &row.ConsentV, &row.ConsentIP, &row.ConsentUA, &row.Amount, &row.Area, &row.Payload, &row.Created)
	if err == sql.ErrNoRows {
		return leadRow{}, notFound()
	}
	return row, err
}

func (s *Server) rotateLead(ctx context.Context, id string) (string, error) {
	tok, err := s.issueStep("")
	if err != nil {
		return "", err
	}
	key, err := s.stepKey(ctx)
	if err != nil {
		return "", err
	}
	st, err := modulekit.VerifyStepToken(key, tok, s.now())
	if err != nil {
		return "", err
	}
	row, err := s.loadLead(ctx, id)
	if err != nil {
		return "", err
	}
	var p leadPayload
	if err := json.Unmarshal([]byte(row.Payload), &p); err != nil {
		return "", err
	}
	p.Nonce = st.Nonce
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	_, err = s.c.DB.ExecContext(ctx, `UPDATE leads SET nonce=$2,payload_json=$3,updated_at=$4 WHERE id=$1`, id, st.Nonce, string(raw), s.now())
	return tok, err
}

func areaOf(lead leadRow) string {
	if lead.Area.Valid {
		return lead.Area.String
	}
	return ""
}

// An outage requires a full configured interval of failed attempts since the
// last successful card. A first isolated decline does not trigger an alert.
func (s *Server) watchOutage(ctx context.Context) error {
	if err := s.watchCardRejections(ctx); err != nil {
		return err
	}
	hours, err := s.intSetting(ctx, "payment_outage_hours")
	if err != nil {
		return err
	}
	if hours < one {
		return nil
	}
	since := s.now().Add(-durationMinutes(hours * sixty))
	var first, lastOK sql.NullTime
	var recent int
	if err := s.c.DB.QueryRowContext(ctx, `SELECT min(attempted_at),max(succeeded_at) FROM card_attempts`).Scan(&first, &lastOK); err != nil {
		return err
	}
	if err := s.c.DB.QueryRowContext(ctx, `SELECT count(*) FROM card_attempts WHERE attempted_at>=$1`, since).Scan(&recent); err != nil {
		return err
	}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT l.id,COALESCE(NULLIF(i.result_json,'')::jsonb->>'status','') FROM card_intents i JOIN leads l ON i.workflow_key='public:' || l.id
 WHERE l.paid=false AND l.step_reached NOT IN ('paid','booked') AND i.created_at<=$1 AND (NULLIF(i.result_json,'')::jsonb->>'status'='approved' OR
 (COALESCE(NULLIF(i.result_json,'')::jsonb->>'status','') IN ('','pending') AND EXISTS(SELECT 1 FROM card_tokens t WHERE t.workflow_key=i.workflow_key)))
 AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id)
 AND NOT EXISTS(SELECT 1 FROM bookings b WHERE b.lead_id=l.id)
 AND NOT EXISTS(SELECT 1 FROM approval_resolutions r WHERE r.lead_id=l.id)`, since)
	if err != nil {
		return err
	}
	var stuck []struct{ id, status string }
	for rows.Next() {
		var entry struct{ id, status string }
		if err := rows.Scan(&entry.id, &entry.status); err != nil {
			rows.Close()
			return err
		}
		stuck = append(stuck, entry)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var alertErr error
	for _, entry := range stuck {
		title := "Approved public intake payments need staff attention: booking is incomplete"
		if entry.status != "approved" {
			title = "Card payment pending; intake is incomplete; staff review needed"
		}
		alertErr = errors.Join(alertErr, s.alertApprovedLead(ctx, entry.id, title))
	}
	staffRows, err := s.c.DB.QueryContext(ctx, `SELECT i.workflow_key FROM card_intents i JOIN card_tokens t USING (workflow_key)
 WHERE i.workflow_key NOT LIKE 'public:%' AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id) AND i.created_at<=$1 AND COALESCE(NULLIF(i.result_json,'')::jsonb->>'status','') IN ('','pending')
 AND NOT EXISTS(SELECT 1 FROM intake_calls c WHERE c.idempotency_key=i.workflow_key AND c.matter_id IS NOT NULL)`, since)
	if err != nil {
		return errors.Join(alertErr, err)
	}
	var staffKeys []string
	for staffRows.Next() {
		var key string
		if err := staffRows.Scan(&key); err != nil {
			staffRows.Close()
			return errors.Join(alertErr, err)
		}
		staffKeys = append(staffKeys, key)
	}
	err = staffRows.Err()
	staffRows.Close()
	if err != nil {
		return errors.Join(alertErr, err)
	}
	for _, key := range staffKeys {
		alertErr = errors.Join(alertErr, s.alertCardContinuation(ctx, key, "Card payment pending; intake is incomplete; staff review needed"))
	}
	// Continuation notices and an actual processor outage have independent claims.
	if !first.Valid || first.Time.After(since) || (lastOK.Valid && lastOK.Time.After(since)) || recent == zero {
		return alertErr
	}
	window, err := s.intSetting(ctx, "payment_outage_alert_window_hours")
	if err != nil {
		return err
	}
	if window < one {
		return unprocessable("The payment outage alert window must be positive.", nil)
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('intake-outage-alert'))`); err != nil {
		return err
	}
	var alerted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM outage_alerts WHERE id NOT LIKE 'continuation:%' AND claimed_at>$1)`, s.now().Add(-durationMinutes(window*sixty))).Scan(&alerted); err != nil {
		return err
	}
	if alerted {
		return alertErr
	}
	id := "outage:" + newID()
	if _, err := tx.ExecContext(ctx, `INSERT INTO outage_alerts(id,claimed_at) VALUES ($1,$2)`, id, s.now()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := s.notifyAdmins(withoutPublicStep(ctx), "Public intake card payments are not going through", "/modules/intake/tabs/home"); err != nil {
		_, cleanupErr := s.c.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM outage_alerts WHERE id=$1`, id)
		return errors.Join(alertErr, err, cleanupErr)
	}
	return alertErr
}

func publicBookingPending() error {
	return &inputError{Status: http.StatusServiceUnavailable, Code: "firm_zone_pending", Msg: "Public booking is unavailable. Please contact the firm."}
}

// Immediate staff alert uses the existing optional notifications scope. Failed
// delivery leaves the claim retryable; the watch also sees unresolved approvals.
func (s *Server) notifyApprovedContinuation(ctx context.Context, key string) error {
	if !strings.HasPrefix(key, "public:") {
		return nil
	}
	return s.alertApprovedLead(ctx, strings.TrimPrefix(key, "public:"), "Card approved but public intake booking is incomplete; staff review needed")
}
