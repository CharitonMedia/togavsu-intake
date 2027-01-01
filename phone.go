package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Phone intake. The duplicate guard runs before any core write. One idempotency key
// covers the whole call, so a retry writes nothing new. A declined card leaves a
// decline record and no matter. A portal-account failure leaves the paid matter.

const (
	portalNotMade  = "not_made"
	portalMade     = "made"
	portalDeferred = "not_yet"
	portalMessage  = "Portal account not made"
)

type phoneRequest struct {
	IdempotencyKey string
	First          string
	Last           string
	Email          string
	Phone          string
	PracticeAreaID string
	Referral       string
	Situation      string
	Emergency      bool
	Notes          string
	NewContact     bool `json:",omitempty"`
	ContactID      string
	Force          bool
	AttachMatterID string
	Format         string
	Date           string
	Time           string
	Method         string
	AmountCents    int
	AmountSet      bool
	PaymentToken   string
	StartsAt       string
	AttorneyUserID string
	Others         []string
}

func personName(p map[string]any) string {
	name := str(p, "name")
	if name == "" {
		name = strings.TrimSpace(str(p, "given_name") + " " + str(p, "family_name"))
	}
	if name == "" {
		name = strings.TrimSpace(str(p, "first") + " " + str(p, "last"))
	}
	return name
}

func parsePhone(m map[string]any) phoneRequest {
	caller := nested(m, "caller")
	appt := nested(m, "appointment")
	pay := nested(m, "payment")
	amt, ok := num(pay, "amount_cents")
	if !ok {
		amt, ok = num(m, "amount_cents")
	}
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
	return phoneRequest{
		IdempotencyKey: firstNonEmpty(str(m, "idempotency_key"), str(m, "idempotency")),
		First:          firstNonEmpty(str(caller, "given_name"), str(caller, "first_name"), str(m, "first_name"), str(m, "first"), str(caller, "first")),
		Last:           firstNonEmpty(str(caller, "family_name"), str(caller, "last_name"), str(m, "last_name"), str(m, "last"), str(caller, "last")),
		Email:          strings.ToLower(firstNonEmpty(str(caller, "email"), str(m, "email"))),
		Phone:          firstNonEmpty(str(caller, "phone"), str(m, "phone")),
		PracticeAreaID: firstNonEmpty(str(m, "practice_area_id"), str(appt, "practice_area_id")),
		Referral:       firstNonEmpty(str(m, "referral_other"), str(m, "referral_source")),
		Situation:      str(m, "situation"),
		Emergency:      truth(m, "emergency"),
		Notes:          firstNonEmpty(str(m, "notes"), str(m, "call_notes")),
		NewContact:     truth(m, "new_contact"),
		ContactID:      str(m, "contact_id"),
		Force:          truth(m, "force_matter") || truth(m, "force"),
		AttachMatterID: str(m, "attach_matter_id"),
		Format:         firstNonEmpty(str(appt, "format"), str(m, "format")),
		Date:           firstNonEmpty(str(appt, "date"), str(m, "date")),
		Time:           firstNonEmpty(str(appt, "time"), str(m, "time")),
		StartsAt:       firstNonEmpty(str(appt, "starts_at"), str(m, "starts_at")),
		Method:         strings.ToLower(firstNonEmpty(str(pay, "method"), str(m, "method"))),
		AmountCents:    amt,
		AmountSet:      ok,
		PaymentToken:   firstNonEmpty(str(pay, "token"), str(pay, "payment_token"), str(m, "payment_token")),
		AttorneyUserID: str(m, "attorney_user_id"),
		Others:         others,
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func normalizeE164(raw string) (string, error) {
	return normalizePhone(raw, "")
}

func normalizePhone(raw, country string) (string, error) {
	raw = strings.TrimSpace(raw)
	message := "Please enter the phone number with its area code, like 660-555-0123."
	var b strings.Builder
	for i, r := range raw {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == zero:
		case strings.ContainsRune(" ()-.\t", r):
		default:
			return "", unprocessable(message, nil)
		}
	}
	digits := b.String()
	if len(digits) < e164MinDigits {
		return "", unprocessable(message, nil)
	}
	// Country code 1 uses ten national digits. An eleven-digit number
	// starting with 1 already includes its calling code, even without +.
	includesCountry := country == "1" && len(digits) == ten+one && strings.HasPrefix(digits, country)
	if !strings.HasPrefix(raw, "+") && !includesCountry {
		digits = country + digits
	}
	if national := strings.TrimPrefix(digits, "1"); strings.HasPrefix(digits, "1") && len(national) != ten {
		return "", unprocessable(message, nil)
	}
	if len(digits) > e164MaxDigits || strings.HasPrefix(digits, "0") {
		return "", unprocessable(message, nil)
	}
	return "+" + digits, nil
}

func (s *Server) staffPhone(ctx context.Context, raw string) (string, error) {
	st, err := s.settings(ctx)
	if err != nil {
		return "", err
	}
	country := strings.TrimSpace(st["default_country_calling_code"])
	if country == "" || strings.HasPrefix(country, "0") || len(country) > three || strings.Trim(country, "0123456789") != "" {
		return "", unprocessable("Set the default country calling code in Intake settings, like 1 for the United States.", nil)
	}
	return normalizePhone(raw, country)
}

func (s *Server) phoneIntakeAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	in := parsePhone(m)
	if choice := str(m, "appointment_choice"); choice == "none" {
		in.Date = ""
		in.Time = ""
	} else if choice == "book" && (in.Date == "" || in.Time == "") {
		err := unprocessable("Choose a date and time, or choose No appointment yet.", nil)
		if wantsPage(r) != "" {
			s.renderPhone(w, r, v, in, err)
		} else {
			s.fail(w, r, err)
		}
		return
	}
	if key := strings.TrimSpace(r.Header.Get("Idempotency-Key")); key != "" {
		in.IdempotencyKey = key
	}
	if in.Method == "card" {
		quote := "quoted_standard_cents"
		if in.Emergency {
			quote = "quoted_emergency_cents"
		}
		quoted, known := num(m, quote)
		if !known {
			err = missingQuote(quote)
		} else {
			err = s.checkCardQuote(r.Context(), v.Token, in.IdempotencyKey, in.Emergency, quoted, nil)
		}
		if err != nil {
			if wantsPage(r) != "" {
				s.renderPhone(w, r, v, in, err)
			} else {
				s.fail(w, r, err)
			}
			return
		}
	}
	out, err := s.takeCall(r.Context(), v, in)
	if err != nil {
		if wantsPage(r) != "" {
			s.renderPhone(w, r, v, in, err)
			return
		}
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		r.Form.Set("_return", "/phone-intake/"+str(out, "id"))
	}
	status := http.StatusCreated
	if replayed, _ := out["replayed"].(bool); replayed {
		status = http.StatusOK
	}
	s.done(w, r, status, out)
}

func (s *Server) takeCall(ctx context.Context, v viewer, in phoneRequest) (out map[string]any, resultErr error) {
	if s.c.DB == nil {
		return nil, unprocessable("Intake storage is not configured. Ask an admin to check the module installation.", nil)
	}
	if in.IdempotencyKey == "" {
		return nil, unprocessable("Open a new intake call and submit the form again.", nil)
	}
	if strings.HasPrefix(in.IdempotencyKey, "public:") {
		return nil, unprocessable("Use a key without the public: prefix for a staff call. That prefix is reserved for public intake.", nil)
	}
	if in.Method == "card" && len(in.IdempotencyKey)+len(":processor-recording") > coreIdempotencyMax {
		return nil, unprocessable("Use a shorter intake key for payment recording.", nil)
	}
	// Claim without holding a workflow-pool connection across core requests.
	// A separate session lock protects the key and disappears on process death.
	if err := s.claimCall(ctx, in.IdempotencyKey); err != nil {
		return nil, err
	}
	approvedCard := false
	defer func() {
		if resultErr != nil {
			approved, err := s.cardApproved(context.WithoutCancel(ctx), in.IdempotencyKey)
			if err != nil {
				s.c.Log.Print("intake: approval lookup failed")
			}
			if approvedCard || approved {
				if isInputCode(resultErr, "workflow_adoption_busy") {
					// A step is still being saved. The same person retries in a moment.
				} else if isInputCode(resultErr, "idempotency_conflict") || isInputCode(resultErr, "workflow_adoption_refused") {
					if err := s.alertWorkflowConflict(context.WithoutCancel(ctx), in.IdempotencyKey); err != nil {
						s.c.Log.Print("intake: workflow conflict notification failed; retry will try again")
					}
				} else if isInputCode(resultErr, "slot_unavailable") {
					// The paid caller keeps the slot refusal so staff can pick a new
					// time, and the admins hear once that a paid intake has no booking.
					if err := s.alertApprovedSlotTaken(context.WithoutCancel(ctx), in.IdempotencyKey); err != nil {
						s.c.Log.Print("intake: approved slot notification failed; retry will try again")
					}
				} else {
					if err := s.alertCardContinuation(context.WithoutCancel(ctx), in.IdempotencyKey, "Card approved but staff intake is incomplete; admin review needed"); err != nil {
						s.c.Log.Print("intake: approved continuation notification failed; outage watch will retry")
					}
					resultErr = &inputError{Status: http.StatusConflict, Code: "payment_continuation_pending", Msg: "The card was approved, but intake is incomplete. Retry with the same key; do not pay again."}
				}
			}
		}
	}()
	defer func() {
		err := s.releaseCall(context.WithoutCancel(ctx), in.IdempotencyKey)
		if err != nil {
			resultErr = errors.Join(resultErr, err)
		}
	}()
	defer func() {
		// A confirmed decline, a refused card or a refused fee ends this attempt: nothing
		// was charged and the form continues under a new key, so nothing is left to finish.
		if isInputCode(resultErr, "card_declined") || isInputCode(resultErr, "card_rejected") || feeRefusal(resultErr) {
			if err := s.deleteDraft(context.WithoutCancel(ctx), in.IdempotencyKey); err != nil {
				s.c.Log.Print("intake: unfinished intake clean-up failed; an admin can dismiss it")
			}
		}
	}()
	legacyInput := in
	legacyInput.PaymentToken = ""
	legacyInput.AmountCents, legacyInput.AmountSet = zero, false
	if in.First == "" || in.Last == "" || in.Email == "" || in.Phone == "" {
		return nil, unprocessable("Enter the caller's first name, last name, email and phone.", nil)
	}
	phone, err := s.staffPhone(ctx, in.Phone)
	if err != nil {
		return nil, err
	}
	in.Phone = phone
	entered := in
	callerInput := workflowInput(in)
	if err := s.staffWorkflow(ctx, v, in.IdempotencyKey, callerInput, legacyInput); err != nil {
		return nil, err
	}
	if err := s.prepareContinuation(ctx, v.Token, in.IdempotencyKey); err != nil {
		return nil, err
	}
	if existing, ok, err := s.callByKey(ctx, in.IdempotencyKey); err != nil {
		return nil, err
	} else if ok {
		if err := s.callAccess(ctx, v, existing); err != nil {
			return nil, err
		}
		if existing.Decline == "" {
			// Saved already. A stop between the save and its clean-up ends here.
			if err := s.deleteDraft(ctx, in.IdempotencyKey); err != nil {
				return nil, err
			}
			if existing.EventID.Valid {
				t, _, err := s.loadTerms(ctx, in.IdempotencyKey)
				if err == nil {
					s.consultationConfirmation(ctx, v.Token, existing.EventID.String, existing.ContactID, existing.MatterID.String, existing.Method, t.Fee, existing.Portal, "/modules/intake/tabs/home")
				}
			}
			return s.callView(ctx, v, existing, false), nil
		}
	}
	if in.PracticeAreaID == "" {
		return nil, unprocessable("Choose a practice area.", nil)
	}
	limit, err := s.intSetting(ctx, "situation_length")
	if err != nil {
		return nil, err
	}
	if len([]rune(in.Situation)) > limit {
		return nil, unprocessable("Shorten the situation to "+strconvI(limit)+" characters.", nil)
	}
	// Once an intent exists, its server-priced amount stays bound even if the
	// firm's fee setting changes before recovery. A retry cannot become a charge
	// for the new fee or strand the already-approved continuation.
	terms, hadTerms, err := s.loadTerms(ctx, in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	var fee int
	var originalProvider string
	err = s.c.DB.QueryRowContext(ctx, `SELECT amount_cents,provider_module_id FROM card_intents WHERE workflow_key=$1 AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=card_intents.intent_id AND r.code IN ('consult_fee_off','consult_fee_unset','consult_fee_changed')) AND NOT EXISTS(SELECT 1 FROM card_fee_resets f WHERE f.intent_id=card_intents.intent_id)`, in.IdempotencyKey).Scan(&fee, &originalProvider)
	hadCard := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if hadCard && in.Method != "card" {
		return nil, conflictErr("idempotency_conflict", "Recover the original card attempt with the same key and method.", nil)
	}
	method := in.Method
	if method == "" {
		method = "check"
	}
	var provider string
	if hadTerms {
		if method != terms.Method {
			return nil, conflictErr("idempotency_conflict", "Recover the original intake with the same payment method.", nil)
		}
		provider = terms.Provider
	} else if hadCard {
		provider = originalProvider
	} else if method == "card" {
		provider, _ = s.cardProcessor(ctx, v.Token)
	}
	if hadTerms {
		fee = terms.Fee
	} else if !hadCard && method != "waived" && method != "pro_bono" && method != "none" {
		fee, err = (feeLookup{s, v.Token}).feeFor(ctx, in.Emergency)
		if err != nil {
			if isInputCode(err, "consult_fee_off") || isInputCode(err, "consult_fee_unset") {
				err = errors.Join(err, s.releaseSlot(context.WithoutCancel(ctx), in.IdempotencyKey))
			}
			return nil, err
		}
	}
	if method == "none" && !hadTerms && !hadCard {
		fees, err := s.consultFees(ctx, v.Token)
		if err != nil {
			return nil, err
		}
		if fees.Enabled {
			return nil, unprocessable("Choose a payment method.", nil)
		}
	}
	// The quote guards confirmation; the server alone sets the charge amount.
	in.AmountCents = fee
	legacyDigest, err := legacyCardDigest(in)
	if err != nil {
		return nil, err
	}
	requestDigest, err := cardDigest(in)
	if err != nil {
		return nil, err
	}
	if in.StartsAt != "" {
		date, clock, err := s.civilClock(ctx, v.Token, in.StartsAt)
		if err != nil {
			return nil, err
		}
		in.Date, in.Time = date, clock
	}

	// Keep the original choice when resuming a matter this call created.
	createdMatter := in.AttachMatterID == ""
	var resumeContact, resumeMatter sql.NullString
	err = s.c.DB.QueryRowContext(ctx, `SELECT contact_id,matter_id FROM call_progress WHERE idempotency_key=$1`, in.IdempotencyKey).Scan(&resumeContact, &resumeMatter)
	resuming := err == nil
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if resumeMatter.Valid {
		if err := s.matterVisible(ctx, v.Token, resumeMatter.String); err != nil {
			return nil, err
		}
		in.AttachMatterID = resumeMatter.String
	}
	if in.AttachMatterID != "" {
		if err := s.matterVisible(ctx, v.Token, in.AttachMatterID); err != nil {
			return nil, err
		}
	}
	if err := s.knowCaller(ctx, v.Token, &in, resuming); err != nil {
		return nil, err
	}

	if resumeContact.Valid {
		in.ContactID = resumeContact.String
	}

	if method == "card" && provider == "" {
		return nil, unprocessable("Choose check, cash, waived or pro bono, or ask an admin to connect a payment processor.", nil)
	}

	if method != "card" && method != "check" && method != "cash" && method != "waived" && method != "pro_bono" && method != "none" {
		return nil, unprocessable("Choose card, check, cash, waived or pro bono.", nil)
	}

	if (method == "check" || method == "cash") && in.AmountCents <= zero {
		return nil, unprocessable("Set the consultation fee in Admin > Payments.", nil)
	}
	if err := s.bindWorkflow(ctx, in.IdempotencyKey, "user:"+v.UserID, callerInput); err != nil {
		return nil, err
	}
	// The intake starts here. Save what was entered before any hold, charge or core
	// write, so it can be found and finished if this request stops part way.
	if err := s.saveDraft(ctx, v, draftInput(entered, in.Date, in.Time)); err != nil {
		return nil, err
	}
	savedCalendar, err := s.staffCalendarSnapshot(ctx, v.Token, in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	terminalCard := false
	if method == "card" {
		terminalCard, err = s.sameTerminalCard(ctx, in.IdempotencyKey, in.PaymentToken)
		if err != nil {
			return nil, err
		}
	}
	if ((in.Date != "" && in.Time != "") || savedCalendar != nil) && !terminalCard {
		in.Format, in.AttorneyUserID, err = s.staffBookingChoice(ctx, v.Token, in.IdempotencyKey, in.Date, in.Format, in.AttorneyUserID)
		if err != nil {
			return nil, err
		}
	}
	if in.Date != "" && in.Time != "" && !terminalCard && savedCalendar == nil {
		if err := s.holdCheckedSlot(ctx, in.IdempotencyKey, v.Token, in.Date, in.Time, in.Format, in.Emergency, in.AttorneyUserID); err != nil {
			// A busy replacement can fail before holdSlot replaces the old hold.
			return nil, s.releaseInvalidSlot(ctx, in.IdempotencyKey, err)
		}
	}
	terms, err = s.saveTerms(ctx, v.Token, in.IdempotencyKey, method, provider, fee)
	if err != nil {
		return nil, err
	}
	if method == "card" {
		receipt, err := s.authorizeCard(ctx, v.Token, in.IdempotencyKey, provider, requestDigest, in.PaymentToken, in.AmountCents, chargeTerms{FeeType: lawPayFeeType(in.Emergency), ContactID: in.ContactID}, legacyDigest)
		if err != nil {
			var failure *inputError
			if errors.As(err, &failure) && failure.Code == "card_rejected" || feeRefusal(err) {
				return nil, errors.Join(err, s.releaseSlot(context.WithoutCancel(ctx), in.IdempotencyKey))
			}
			return nil, err
		}
		if receipt.Status == "approved" {
			approvedCard = true
		}
		if receipt.Status == "declined" {
			out, err := s.recordDecline(ctx, v, in)
			if err != nil {
				return nil, err
			}
			if err := s.releaseSlot(ctx, in.IdempotencyKey); err != nil {
				return nil, err
			}
			return nil, &inputError{Status: http.StatusPaymentRequired, Code: "card_declined", Msg: "The card was declined. Choose another payment method or try a fresh card.", Extra: out}
		}
	}
	if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO call_progress(idempotency_key) VALUES ($1) ON CONFLICT DO NOTHING`, in.IdempotencyKey); err != nil {
		return nil, err
	}
	opened, err := s.openingDate(ctx, v.Token, in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	contactID := in.ContactID
	if contactID == "" {
		c, err := s.createContact(ctx, v.Token, in.IdempotencyKey+":contact", in.First, in.Last)
		if err != nil {
			return nil, err
		}
		contactID = c.ID
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE call_progress SET contact_id=$2 WHERE idempotency_key=$1`, in.IdempotencyKey, contactID); err != nil {
		return nil, err
	}
	if err := s.createPhone(ctx, v.Token, in.IdempotencyKey+":phone", contactID, in.Phone); err != nil && (!isStatus(err, http.StatusConflict) || isCode(err, "idempotency_conflict")) {
		return nil, err
	}
	if err := s.createEmail(ctx, v.Token, in.IdempotencyKey+":email", contactID, in.Email); err != nil && (!isStatus(err, http.StatusConflict) || isCode(err, "idempotency_conflict")) {
		return nil, err
	}

	matterID := in.AttachMatterID
	if matterID == "" {
		name := strings.TrimSpace(in.First + " " + in.Last)
		m, err := s.createStaffMatter(ctx, v.Token, in.IdempotencyKey+":matter", name, opened, in)
		if err != nil {
			return nil, err
		}
		matterID = m.ID
	}

	if _, err := s.c.DB.ExecContext(ctx, `UPDATE call_progress SET matter_id=$2 WHERE idempotency_key=$1`, in.IdempotencyKey, matterID); err != nil {
		return nil, err
	}
	// The party operation resumes even when the preceding matter write succeeded.
	if err := s.createParty(ctx, v.Token, in.IdempotencyKey+":party", matterID, contactID); err != nil {
		return nil, err
	}
	var paymentID, operatingPaymentID string
	switch method {
	case "card":
		if provider == coreLawPay {
			operatingPaymentID, err = s.recordLawPayCard(ctx, v.Token, in.IdempotencyKey, contactID, matterID, in.AmountCents)
			paymentID = operatingPaymentID
		} else {
			paymentID, err = s.recordApprovedCard(ctx, v.Token, in.IdempotencyKey, provider, contactID, matterID, in.AmountCents)
		}
		if err != nil {
			return nil, err
		}
	case "waived", "pro_bono", "none":
	default:
		if in.AmountCents <= zero {
			return nil, unprocessable("Set the consultation fee in Admin > Payments.", nil)
		}
		pay, err := s.createPayment(ctx, v.Token, in.IdempotencyKey+":pay", map[string]any{"contact_id": contactID, "matter_id": matterID, "amount_cents": in.AmountCents, "destination": "operating", "method": method, "source": "intake", "status": "completed"})
		if err != nil {
			return nil, err
		}
		paymentID = pay.ID
	}

	var eventID, videoJoin, videoMessage string
	if (in.Date != "" && in.Time != "") || savedCalendar != nil {
		var start, end time.Time
		if savedCalendar != nil {
			var from, to string
			if err := json.Unmarshal(savedCalendar["starts_at"], &from); err != nil {
				return nil, err
			}
			if err := json.Unmarshal(savedCalendar["ends_at"], &to); err != nil {
				return nil, err
			}
			start, err = time.Parse(time.RFC3339, from)
			if err != nil {
				return nil, err
			}
			end, err = time.Parse(time.RFC3339, to)
		} else {
			var dur int
			start, dur, err = s.slotInstant(ctx, v.Token, in.Date, in.Time, in.Emergency)
			end = start.Add(durationMinutes(dur))
		}
		if err != nil {
			return nil, err
		}
		// The saved owner records whether the create requested phone video.
		// A saved matter alone does not mean an event was requested yet.
		body, err := s.consultEventRequest(ctx, in.IdempotencyKey, matterID, start, end, in.Format, in.AttorneyUserID)
		if err != nil {
			return nil, err
		}
		if err := s.describeConsult(ctx, v.Token, body, consultDetails{Client: strings.TrimSpace(in.First + " " + in.Last), Phone: in.Phone, Email: in.Email, AreaID: in.PracticeAreaID, Emergency: in.Emergency}, in.Format); err != nil {
			return nil, err
		}
		ev, err := s.createCalendarEvent(ctx, v.Token, in.IdempotencyKey+":event", body)
		if err != nil {
			return nil, err
		}
		eventID = ev.ID
		// A replay returns the original event, even if zone/duration settings
		// changed while its response was lost. Use its times for local work too.
		start, err = time.Parse(time.RFC3339, ev.StartsAt)
		if err != nil {
			return nil, err
		}
		end, err = time.Parse(time.RFC3339, ev.EndsAt)
		if err != nil {
			return nil, err
		}
		dur := int(end.Sub(start).Minutes())
		if in.Format == "video" {
			videoJoin, videoMessage, err = s.directVideoLink(ctx, in.IdempotencyKey, v.Token, eventID, start, dur)
			if err != nil {
				return nil, err
			}
		}
		if err := s.insertBooking(ctx, "", "", matterID, eventID, in.Format, start, dur); err != nil {
			return nil, err
		}
	}

	// Assign the attorney only after the keyed calendar write fixes the booking.
	// Existing matters retain their billing and responsible attorney.
	matterChanges := map[string]any{}
	if method == "pro_bono" {
		matterChanges["billing_type"] = "pro_bono"
	}
	if eventID != "" && in.AttorneyUserID != "" {
		matterChanges["responsible_attorney_user_id"] = in.AttorneyUserID
	}
	if createdMatter && len(matterChanges) > zero {
		if err := s.callIdem(ctx, http.MethodPatch, "/api/v1/matters/"+matterID, v.Token, in.IdempotencyKey+":matter-intake", matterChanges, nil); err != nil {
			return nil, err
		}
	}
	// The matter's own pro bono field, apart from its billing type. It is a request of
	// its own under its own key: the update above is saved under its key, so a new
	// field there would break a call retried across the upgrade.
	if createdMatter && method == "pro_bono" {
		err := s.callIdem(ctx, http.MethodPatch, "/api/v1/matters/"+matterID, v.Token, in.IdempotencyKey+":pro-bono", map[string]any{"pro_bono": true}, nil)
		if proBonoMarkerOff(err) {
			// The firm turned its Pro bono marker off. The billing type already says pro bono.
			s.c.Log.Print("intake: the Pro bono marker is turned off, so the new matter has billing type pro bono without it")
		} else if err != nil {
			return nil, err
		}
	}

	if note := callNote(in); note != "" {
		if err := s.createNote(ctx, v.Token, in.IdempotencyKey+":note", matterID, "Intake call", note); err != nil {
			return nil, err
		}
	}
	summary := "Intake call. Consult fee: " + paymentLabel(method)
	if in.Force {
		summary = "Forced a new matter despite an existing one in the same practice area. Consult fee: " + paymentLabel(method)
	}
	if err := s.writeEvent(ctx, v.Token, in.IdempotencyKey+":timeline", "intake.call_taken", matterID, summary); err != nil {
		return nil, err
	}

	hits, err := s.conflictPeople(ctx, v.Token, matterID, in.IdempotencyKey, append([]string{in.First + " " + in.Last}, in.Others...))
	if err != nil {
		return nil, err
	}

	portalStatus := portalDeferred
	portalMsg := ""
	if eventID != "" || paymentID != "" || operatingPaymentID != "" {
		portalStatus = portalMade
		if err := s.grantPortal(ctx, v.Token, in.IdempotencyKey+":portal", contactID, in.Email); err != nil {
			if isInputCode(err, "idempotency_conflict") {
				return nil, err
			}
			portalStatus = portalNotMade
			portalMsg = portalMessage
		}
	}
	if eventID != "" {
		s.consultationConfirmation(ctx, v.Token, eventID, contactID, matterID, method, in.AmountCents, portalStatus, "/modules/intake/tabs/home")
	}
	id := newID()
	hitsJSON, err := json.Marshal(map[string]any{
		"names": append([]string{strings.TrimSpace(in.First + " " + in.Last)}, in.Others...),
		"hits":  hits,
	})
	if err != nil {
		return nil, err
	}
	err = s.insertCall(ctx, in.IdempotencyKey, operatingPaymentID, `INSERT INTO intake_calls
		(id, contact_id, matter_id, practice_area_id, referral_source, situation, emergency, payment_method, payment_id, calendar_event_id, call_notes, portal_status, force_matter, conflict_hits_json, idempotency_key, created_at, portal_email)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,''),NULLIF($10,''),$11,$12,$13,$14,$15,$16,$17)`,
		id, contactID, matterID, in.PracticeAreaID, in.Referral, in.Situation, in.Emergency, method, paymentID, eventID, in.Notes, portalStatus, in.Force, string(hitsJSON), in.IdempotencyKey, s.now(), in.Email)
	if err != nil {
		if existing, ok, err2 := s.callByKey(ctx, in.IdempotencyKey); err2 == nil && ok {
			return s.callView(ctx, v, existing, false), nil
		}
		return nil, err
	}
	out = map[string]any{
		"id": id, "contact_id": contactID, "matter_id": matterID, "payment_method": method,
		"payment_id": firstNonEmpty(paymentID, operatingPaymentID), "calendar_event_id": eventID, "portal_status": portalStatus,
		"conflict_hits": json.RawMessage(hitsJSON), "idempotency_key": in.IdempotencyKey, "forced": in.Force,
	}
	if eventID != "" {
		out["confirmation_status"], out["confirmation_reason"] = s.confirmationOutcome(ctx, eventID)
	}
	if videoJoin != "" {
		out["video_join_url"] = videoJoin
	}
	if videoMessage != "" {
		out["video_message"] = videoMessage
	}
	if portalStatus == portalDeferred {
		out["message"] = "Portal account not made yet"
		out["retry"] = "/api/phone-intake/" + id + "/portal-retry"
	}
	if portalMsg != "" {
		out["message"] = portalMsg
		out["retry"] = "/api/phone-intake/" + id + "/portal-retry"
	}

	if err := s.releaseSlot(ctx, in.IdempotencyKey); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) recordDecline(ctx context.Context, v viewer, in phoneRequest) (map[string]any, error) {
	c := coreContact{ID: in.ContactID}
	var err error
	if c.ID == "" {
		c, err = s.createContact(ctx, v.Token, in.IdempotencyKey+":contact", in.First, in.Last)
		if err != nil {
			return nil, err
		}
	}
	decline, err := json.Marshal(map[string]any{"method": "card", "outcome": "declined", "amount_cents": in.AmountCents})
	if err != nil {
		return nil, err
	}
	id := newID()
	_, err = s.c.DB.ExecContext(ctx, `INSERT INTO intake_calls
		(id, contact_id, matter_id, practice_area_id, referral_source, situation, emergency, payment_method, payment_decline_json, call_notes, portal_status, force_matter, conflict_hits_json, idempotency_key, created_at)
		VALUES ($1,$2,NULL,$3,$4,$5,$6,'card',$7,$8,'',$9,'[]',$10,$11)`,
		id, c.ID, in.PracticeAreaID, in.Referral, in.Situation, in.Emergency, string(decline), in.Notes, in.Force, in.IdempotencyKey, s.now())
	if err != nil {
		if existing, ok, err2 := s.callByKey(ctx, in.IdempotencyKey); err2 == nil && ok {
			return s.callView(ctx, v, existing, false), nil
		}
		return nil, err
	}
	return map[string]any{
		"id": id, "contact_id": c.ID, "matter_id": nil, "declined": true,
		"payment_method": "card", "decline": json.RawMessage(decline), "idempotency_key": in.IdempotencyKey,
	}, nil
}

func (s *Server) civilClock(ctx context.Context, tok, rfc string) (string, string, error) {
	at, err := time.Parse(time.RFC3339, rfc)
	if err != nil {
		return "", "", unprocessable("Choose a valid appointment time.", nil)
	}
	// An RFC3339 appointment must be interpreted in the firm's actual zone.
	// A failed lookup is retryable; UTC could select another slot and release
	// the workflow's original hold as though its appointment were invalid.
	zone, err := s.firmZone(ctx, tok)
	if err != nil {
		return "", "", err
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return "", "", err
	}
	local := at.In(loc)
	return local.Format("2006-01-02"), local.Format("15:04"), nil
}

func (s *Server) phoneDetailAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	row, ok, err := s.callByID(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		s.fail(w, r, notFound())
		return
	}
	if err := s.callAccess(r.Context(), v, row); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.callView(r.Context(), v, row, false))
}

func (s *Server) retryPortalAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	id := r.PathValue("id")
	var contactID, email, matterID, status string
	var matter sql.NullString
	err := s.c.DB.QueryRowContext(r.Context(), `SELECT contact_id, matter_id, portal_status, portal_email FROM intake_calls WHERE id = $1`, id).Scan(&contactID, &matter, &status, &email)
	if err == sql.ErrNoRows {
		s.fail(w, r, notFound())
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if matter.Valid {
		matterID = matter.String
	}
	if matterID == "" {
		s.fail(w, r, unprocessable("Save a matter before making a portal account.", nil))
		return
	}
	if err := s.matterVisible(r.Context(), v.Token, matterID); err != nil {
		s.fail(w, r, err)
		return
	}
	if email == "" {
		s.done(w, r, http.StatusOK, map[string]any{"id": id, "matter_id": matterID, "portal_status": portalNotMade, "message": portalMessage})
		return
	}
	if status == portalMade {
		s.done(w, r, http.StatusOK, map[string]any{"id": id, "matter_id": matterID, "portal_status": portalMade})
		return
	}
	if err := s.grantPortal(r.Context(), v.Token, "portal-retry:"+id+":"+newID(), contactID, email); err != nil {
		if _, saveErr := s.c.DB.ExecContext(r.Context(), `UPDATE intake_calls SET portal_status=$2 WHERE id=$1`, id, portalNotMade); saveErr != nil {
			s.fail(w, r, saveErr)
			return
		}
		s.done(w, r, http.StatusOK, map[string]any{"id": id, "matter_id": matterID, "portal_status": portalNotMade, "message": portalMessage})
		return
	}
	if _, err := s.c.DB.ExecContext(r.Context(), `UPDATE intake_calls SET portal_status = $2 WHERE id = $1`, id, portalMade); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"id": id, "matter_id": matterID, "portal_status": portalMade})
}

type storedCall struct {
	ID        string
	ContactID string
	MatterID  sql.NullString
	Method    string
	PaymentID sql.NullString
	Decline   string
	EventID   sql.NullString
	Portal    string
	Force     bool
	Hits      string
	Key       string
	Practice  string
}

func (s *Server) callByID(ctx context.Context, id string) (storedCall, bool, error) {
	var c storedCall
	err := s.c.DB.QueryRowContext(ctx, `SELECT id, contact_id, matter_id, payment_method, COALESCE(payment_id, (SELECT r.operating_payment_id FROM operating_receipts r WHERE r.intake_call_id=intake_calls.id)), payment_decline_json, calendar_event_id, portal_status, force_matter, conflict_hits_json, idempotency_key, practice_area_id
		FROM intake_calls WHERE id = $1`, id).Scan(&c.ID, &c.ContactID, &c.MatterID, &c.Method, &c.PaymentID, &c.Decline, &c.EventID, &c.Portal, &c.Force, &c.Hits, &c.Key, &c.Practice)
	if err == sql.ErrNoRows {
		return storedCall{}, false, nil
	}
	if err != nil {
		return storedCall{}, false, err
	}
	return c, true, nil
}

func (s *Server) callByKey(ctx context.Context, key string) (storedCall, bool, error) {
	var c storedCall
	err := s.c.DB.QueryRowContext(ctx, `SELECT id, contact_id, matter_id, payment_method, COALESCE(payment_id, (SELECT r.operating_payment_id FROM operating_receipts r WHERE r.intake_call_id=intake_calls.id)), payment_decline_json, calendar_event_id, portal_status, force_matter, conflict_hits_json, idempotency_key, practice_area_id
		FROM intake_calls WHERE idempotency_key = $1`, key).Scan(&c.ID, &c.ContactID, &c.MatterID, &c.Method, &c.PaymentID, &c.Decline, &c.EventID, &c.Portal, &c.Force, &c.Hits, &c.Key, &c.Practice)
	if err == sql.ErrNoRows {
		return storedCall{}, false, nil
	}
	if err != nil {
		return storedCall{}, false, err
	}
	return c, true, nil
}

func (s *Server) callView(ctx context.Context, v viewer, c storedCall, fresh bool) map[string]any {
	_ = fresh
	out := map[string]any{
		"id": c.ID, "contact_id": c.ContactID, "payment_method": c.Method,
		"portal_status": c.Portal, "forced": c.Force, "idempotency_key": c.Key, "replayed": true,
	}
	if c.MatterID.Valid {
		out["matter_id"] = c.MatterID.String
	} else {
		out["matter_id"] = nil
		out["declined"] = true
	}
	if c.PaymentID.Valid {
		out["payment_id"] = c.PaymentID.String
	}
	if c.EventID.Valid {
		out["calendar_event_id"] = c.EventID.String
		out["confirmation_status"], out["confirmation_reason"] = s.confirmationOutcome(ctx, c.EventID.String)
		var format string
		err := s.c.DB.QueryRowContext(ctx, `SELECT format FROM bookings WHERE calendar_event_id=$1`, c.EventID.String).Scan(&format)
		if err == nil && format == "video" {
			link, message, readErr := s.bookingVideoStatus(ctx, v.Token, c.Key, c.EventID.String)
			if readErr == nil {
				out["video_join_url"] = link
				out["video_message"] = message
			}
		}
	}
	if c.Decline != "" {
		out["decline"] = json.RawMessage(c.Decline)
	}
	if v.firm() && c.Hits != "" && c.Hits != "[]" {
		out["conflict_hits"] = json.RawMessage(c.Hits)
	}
	if c.Portal == portalDeferred {
		out["message"] = "Portal account not made yet"
		out["retry"] = "/api/phone-intake/" + c.ID + "/portal-retry"
	}
	if c.Portal == portalNotMade {
		out["message"] = portalMessage
		out["retry"] = "/api/phone-intake/" + c.ID + "/portal-retry"
	}
	return out
}

// knowCaller settles who is calling and which matter the call belongs to, or asks: it
// answers 409 with the possible people or the matter. It writes nothing, so the form asks
// before it takes a card, and a save asks again in case something changed since.
func (s *Server) knowCaller(ctx context.Context, tok string, in *phoneRequest, resuming bool) error {
	matches, err := s.matchContacts(ctx, tok, in.Email, in.Phone)
	if err != nil {
		return err
	}
	ask := func(message string) error {
		return conflictErr("ambiguous_contact", message, map[string]any{"contacts": contactPicks(matches)})
	}
	if in.NewContact {
		in.ContactID = ""
	} else if in.ContactID == "" && len(matches) > zero {
		// One contact with this email, or one with this name among those who share the email
		// or phone, such as a husband and wife, is the caller.
		var named []coreContact
		for _, row := range matches {
			if sameName(row.label(), in.First+" "+in.Last) {
				named = append(named, row)
			}
		}
		switch {
		case len(matches) == one && matches[zero].SameEmail:
			in.ContactID = matches[zero].ID
		case len(named) == one:
			in.ContactID = named[zero].ID
		case len(matches) == one:
			return ask("This phone number belongs to a different name. Pick the caller or make a new person.")
		default:
			return ask("Pick the caller or make a new person.")
		}
	} else if len(matches) > one && !pickListed(matches, in.ContactID) && !resuming {
		return ask("Pick one of the matching contacts.")
	}
	if in.ContactID != "" && in.AttachMatterID == "" && !resuming {
		hit, err := s.existingMatter(ctx, tok, in.ContactID, in.PracticeAreaID)
		if err != nil {
			return err
		}
		if hit != nil && !in.Force {
			return conflictErr("existing_matter", "This caller has a matter in this practice area. Add to it or choose to open a new matter.", map[string]any{
				"matters": []map[string]any{{"id": hit.ID, "number": hit.Number, "name": hit.Name, "status": hit.Status, "closed_on": hit.ClosedOn}},
			})
		}
	}
	return nil
}

func sameName(a, b string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
}

// phoneCheckAPI asks what a save would ask, before the form takes a card. Nothing is saved.
func (s *Server) phoneCheckAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	in := parsePhone(m)
	if err := s.checkCall(r.Context(), v, in); err != nil {
		status, body := statusOf(err)
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ready": true})
}

func (s *Server) checkCall(ctx context.Context, v viewer, in phoneRequest) error {
	if in.First == "" || in.Last == "" || in.Email == "" || in.Phone == "" {
		return unprocessable("Enter the caller's first name, last name, email and phone.", nil)
	}
	phone, err := s.staffPhone(ctx, in.Phone)
	if err != nil {
		return err
	}
	in.Phone = phone
	if in.PracticeAreaID == "" {
		return unprocessable("Choose a practice area.", nil)
	}
	// A call already under way keeps the person and matter it started with.
	var started bool
	if in.IdempotencyKey != "" && s.c.DB != nil {
		if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM call_progress WHERE idempotency_key=$1)`, in.IdempotencyKey).Scan(&started); err != nil {
			return err
		}
	}
	return s.knowCaller(ctx, v.Token, &in, started)
}

// matchContacts lists the contacts with this email or this phone, and which they share.
func (s *Server) matchContacts(ctx context.Context, tok, email, phone string) ([]coreContact, error) {
	var all []coreContact
	at := map[string]int{}
	add := func(rows []coreContact, mark func(*coreContact)) {
		for _, row := range rows {
			if row.ID == "" {
				continue
			}
			i, seen := at[row.ID]
			if !seen {
				i = len(all)
				at[row.ID] = i
				all = append(all, row)
			}
			mark(&all[i])
		}
	}
	if email != "" {
		rows, err := s.listContactsByEmail(ctx, tok, email)
		if err != nil {
			return nil, err
		}
		add(rows, func(c *coreContact) { c.SameEmail = true })
	}
	if phone != "" {
		rows, err := s.listContactsByPhone(ctx, tok, phone)
		if err != nil {
			return nil, err
		}
		add(rows, func(c *coreContact) { c.SamePhone = true })
	}
	return all, nil
}

func contactPicks(rows []coreContact) []map[string]string {
	out := make([]map[string]string, zero, len(rows))
	for _, row := range rows {
		shares := "Same phone"
		if row.SameEmail && row.SamePhone {
			shares = "Same email and phone"
		} else if row.SameEmail {
			shares = "Same email"
		}
		out = append(out, map[string]string{"id": row.ID, "name": row.label(), "shares": shares})
	}
	return out
}

func pickListed(rows []coreContact, id string) bool {
	for _, row := range rows {
		if row.ID == id {
			return true
		}
	}
	return false
}

func (s *Server) existingMatter(ctx context.Context, tok, contactID, areaID string) (*coreMatter, error) {
	days, err := s.intSetting(ctx, "existing_matter_window_days")
	if err != nil {
		return nil, err
	}
	loc := s.location(ctx, tok)
	today := s.now().In(loc)
	matters, err := s.listMatters(ctx, tok, areaID)
	if err != nil {
		return nil, err
	}
	for _, m := range matters {
		if m.PracticeAreaID != "" && m.PracticeAreaID != areaID {
			continue
		}
		if !dateWithin(m.OpenedOn, today, days) && !dateWithin(m.ClosedOn, today, days) {
			continue
		}
		parties, err := s.listParties(ctx, tok, m.ID)
		if err != nil {
			return nil, err
		}
		for _, p := range parties {
			if p.ContactID == contactID {
				hit := m
				return &hit, nil
			}
		}
	}
	return nil, nil
}

func dateWithin(day string, today time.Time, window int) bool {
	if strings.TrimSpace(day) == "" {
		return false
	}
	t, err := time.ParseInLocation("2006-01-02", day, today.Location())
	if err != nil {
		return false
	}
	diff := civilDays(t, today)
	return diff >= zero && diff <= window
}

func civilDays(from, to time.Time) int {
	a := time.Date(from.Year(), from.Month(), from.Day(), zero, zero, zero, zero, from.Location())
	b := time.Date(to.Year(), to.Month(), to.Day(), zero, zero, zero, zero, to.Location())
	n := zero
	if b.Before(a) {
		return -one
	}
	for a.Before(b) {
		a = a.AddDate(zero, zero, one)
		n++
	}
	return n
}

func (s *Server) today(ctx context.Context, tok string) string {
	return s.now().In(s.location(ctx, tok)).Format("2006-01-02")
}

func (s *Server) location(ctx context.Context, tok string) *time.Location {
	name, err := s.firmZone(ctx, tok)
	if err != nil || name == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}

// Dates, when supplied, align with names. An empty date omits that field
// from the create request; public intake supplies it only for the named other party.
func (s *Server) conflictPeople(ctx context.Context, tok, matterID, key string, names []string, dates ...string) ([]any, error) {
	own := map[string]bool{}
	for i, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		var record struct {
			ID string `json:"id"`
		}
		body := map[string]any{"name": name, "source": "intake", "relationship": "other", "scope": "matter", "matter_id": matterID}
		if i < len(dates) && dates[i] != "" {
			body["date_of_birth"] = dates[i]
		}
		if err := s.callIdem(ctx, http.MethodPost, "/api/v1/conflict-records", tok, key+":conflict:"+strconvI(i), body, &record); err != nil {
			return nil, err
		}
		own[record.ID] = true
	}
	raw, err := s.runConflictCheck(ctx, tok, matterID, names)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Hits []any `json:"hits"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Hits == nil {
		doc.Hits = []any{}
	}
	filtered := []any{}
	for _, h := range doc.Hits {
		hit, ok := h.(map[string]any)
		if ok && str(hit, "matched_record_type") == "conflict_record" && own[str(hit, "matched_id")] {
			continue
		}
		filtered = append(filtered, h)
	}
	return filtered, nil
}

func strconvI(n int) string {
	return strings.TrimSpace(strings.ReplaceAll(jsonNumber(n), " ", ""))
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (s *Server) videoLink(ctx context.Context, tok, eventID string, start time.Time, dur int) (string, string) {
	var request, join string
	err := s.c.DB.QueryRowContext(ctx, `SELECT request_json,join_url FROM calendar_direct_links WHERE calendar_event_id=$1`, eventID).Scan(&request, &join)
	if err == nil && join != "" {
		return join, ""
	}
	if err == sql.ErrNoRows {
		st, err := s.settings(ctx)
		if err != nil || st["meeting_host_provider_user_id"] == "" {
			return "", "Choose the video meeting host in Intake settings to add a meeting link."
		}
		raw, _ := json.Marshal(map[string]any{
			"calendar_event_id": eventID, "topic": "Consult", "start": start.Format(time.RFC3339), "duration_minutes": dur, "host_provider_user_id": st["meeting_host_provider_user_id"],
		})
		_, err = s.c.DB.ExecContext(ctx, `INSERT INTO calendar_direct_links(calendar_event_id,request_json) VALUES ($1,$2) ON CONFLICT DO NOTHING`, eventID, string(raw))
		if err == nil {
			err = s.c.DB.QueryRowContext(ctx, `SELECT request_json,join_url FROM calendar_direct_links WHERE calendar_event_id=$1`, eventID).Scan(&request, &join)
		}
		if err != nil {
			return "", "The video link could not be saved. Retry this booking."
		}
	} else if err != nil {
		return "", "The video link could not be read. Retry this booking."
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(request), &body); err != nil {
		return "", "The video link request could not be read. Retry this booking."
	}
	join, err = s.meetingLink(ctx, tok, body)
	if err != nil || join == "" {
		return "", "A meetings provider is linked, and the video link was not returned."
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE calendar_direct_links SET join_url=$2 WHERE calendar_event_id=$1`, eventID, join); err != nil {
		return "", "The video link could not be saved. Retry this booking."
	}
	return join, ""
}

func (s *Server) insertBooking(ctx context.Context, leadID, callID, matterID, eventID, format string, start time.Time, dur int) error {
	_, err := s.c.DB.ExecContext(ctx, `INSERT INTO bookings (id, lead_id, intake_call_id, matter_id, calendar_event_id, format, starts_at, duration_minutes, created_at)
		VALUES ($1, NULLIF($2,''), NULLIF($3,''), NULLIF($4,''), $5, $6, $7, $8, $9) ON CONFLICT (calendar_event_id) DO NOTHING`,
		newID(), leadID, callID, matterID, eventID, format, start.UTC(), dur, s.now())
	return err
}

func (s *Server) paymentMethodsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	proc, linked := s.cardProcessor(r.Context(), v.Token)
	methods := []string{"check", "cash", "waived", "pro_bono"}
	if linked {
		methods = append([]string{"card"}, methods...)
	}
	msg := ""
	if !linked {
		msg = "Card payments need a payment processor. Check, cash, waived and pro bono are available."
	}
	out := map[string]any{"card": linked, "processor_module_id": proc, "methods": methods, "message": msg}
	fees, err := s.consultFees(r.Context(), v.Token)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out["consult_fees"] = fees
	if !fees.Enabled {
		out["card"], out["methods"], out["message"] = false, []string{"none", "waived", "pro_bono"}, feeOffMessage
	} else {
		out["card_fees"] = map[string]*int{feeStandard: fees.Standard, feeEmergency: fees.Emergency}
	}
	writeJSON(w, http.StatusOK, out)
}
