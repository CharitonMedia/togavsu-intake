package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func (s *Server) homePage(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.ensureSeed(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.homeStorage(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	leads, next, err := s.intakeList(r.Context(), v, r.URL.Query().Get("cursor"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	submitted, flags, err := s.staffHomeExtras(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	unfinished, err := s.unfinishedCalls(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	abandoned, err := s.abandonedBookings(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	leadCards, err := s.leadCards(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	today, err := s.sameDayWaiting(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	reviews, err := s.waitingReviews(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	s.renderScreen(w, r, v, http.StatusOK, "home", layoutHome, r.URL.Path, map[string]any{
		"Title": "Intake", "Context": contextToken(r), "CSRF": r.Header.Get(modulekit.FrameSessionCSRFHeader), "Message": r.URL.Query().Get("message"),
		"Leads": leads, "Next": staffHomeURL(v.Token, next), "Submitted": submitted, "Flags": flags, "Unfinished": unfinished, "Abandoned": abandoned, "LeadCards": leadCards, "Reviews": reviews, "Today": today, "Admin": v.admin(),
	}, false)
}

func (s *Server) phonePage(w http.ResponseWriter, r *http.Request, v viewer) {
	in := phoneRequest{IdempotencyKey: newID(), Method: "check", Format: "in_person"}
	// Finish an unfinished intake: the saved details, under the same key.
	if id := r.URL.Query().Get("unfinished"); id != "" {
		d, err := s.unfinishedCall(r.Context(), v, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.renderPhone(w, r, v, d.Input, nil)
		return
	}
	// Handoff caller information is read through the same visibility checks.
	if id := r.URL.Query().Get("lead"); id != "" {
		lead, err := s.leadView(r.Context(), v, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		in.Phone = str(lead, "phone")
	}
	s.renderPhone(w, r, v, in, nil)
}

func (s *Server) phoneDetailPage(w http.ResponseWriter, r *http.Request, v viewer) {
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
	view := s.callView(r.Context(), v, row, false)
	data := map[string]any{"Title": "Intake call saved", "Context": contextToken(r), "CSRF": r.Header.Get(modulekit.FrameSessionCSRFHeader), "Call": view, "ID": row.ID, "Portal": view["message"], "Retry": view["retry"], "Deferred": row.Portal == portalDeferred, "Existing": row.Portal == portalExisting, "Off": row.Portal == portalOff, "Payment": paymentLabel(row.Method), "Paid": row.PaymentID.Valid, "Declined": row.Decline != ""}
	var contact coreContact
	if err := s.call(r.Context(), http.MethodGet, "/api/v1/contacts/"+url.PathEscape(row.ContactID), v.Token, nil, &contact); err != nil {
		s.fail(w, r, err)
		return
	}
	data["Caller"] = contact.label()
	if row.Method == "card" && row.PaymentID.Valid && row.Decline == "" {
		if terms, ok, err := s.loadTerms(r.Context(), row.Key); err == nil && ok && terms.Fee > zero {
			data["PaidAmount"] = money(terms.Fee)
		}
	}
	if row.MatterID.Valid {
		var matter coreMatter
		if err := s.call(r.Context(), http.MethodGet, "/api/v1/matters/"+url.PathEscape(row.MatterID.String), v.Token, nil, &matter); err != nil {
			s.fail(w, r, err)
			return
		}
		data["Matter"] = matter
	}
	if row.EventID.Valid {
		var at time.Time
		var format string
		if err := s.c.DB.QueryRowContext(r.Context(), `SELECT starts_at,format FROM bookings WHERE calendar_event_id=$1`, row.EventID.String).Scan(&at, &format); err == nil {
			data["Appointment"] = at.In(s.location(r.Context(), v.Token)).Format("Monday, January 2, 2006 at 3:04 PM MST")
			data["Format"] = strings.ReplaceAll(format, "_", " ")
		}
	}
	var conflicts struct {
		Hits []map[string]any `json:"hits"`
	}
	_ = json.Unmarshal([]byte(row.Hits), &conflicts)
	data["Hits"] = conflicts.Hits
	s.renderScreen(w, r, v, http.StatusOK, "phone_detail", layoutCall, r.URL.Path, data, false)
}

func (s *Server) widgetPage(w http.ResponseWriter, r *http.Request, v viewer) {
	loc := s.location(r.Context(), v.Token)
	start := weekStart(s.now().In(loc))
	var leads, calls int
	if s.c.DB != nil {
		var err error
		leads, calls, err = s.visibleIntakeCounts(r.Context(), v, start.UTC())
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.render(w, http.StatusOK, "widget", map[string]any{
		"Title": "New intake this week", "Context": contextToken(r), "Leads": leads, "Calls": calls, "Total": leads + calls,
	})
}

func (s *Server) renderPhone(w http.ResponseWriter, r *http.Request, v viewer, in phoneRequest, problem error) {
	if isInputCode(problem, "card_declined") || isInputCode(problem, "card_rejected") || feeRefusal(problem) {
		// A confirmed decline or fee refusal charged nothing. Staff can correct this form or
		// choose another method without changing the original payment attempt.
		in.IdempotencyKey = newID()
	}
	opts, err := s.phoneOptions(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	processor, card := s.cardProcessor(r.Context(), v.Token)
	methods := []string{"check", "cash", "waived", "pro_bono"}
	note := "Card payments need a payment processor."
	if card {
		methods = append([]string{"card"}, methods...)
		note = ""
	}
	fees, err := s.consultFees(r.Context(), v.Token)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	feeText := ""
	if !fees.Enabled {
		methods = []string{"none", "waived", "pro_bono"}
		card = false
		note = feeOffMessage
		if in.Method != "waived" && in.Method != "pro_bono" {
			in.Method = "none"
		}
	} else if amount, err := fees.amount(in.Emergency); err != nil {
		feeText = err.Error()
	} else {
		feeText = "Consultation fee: " + money(amount) + "."
	}
	referrals, areas, limit := opts.ReferralSources, opts.PracticeAreas, opts.SituationLength
	other := in.Referral
	for _, referral := range referrals {
		if referral == in.Referral {
			other = ""
		}
	}
	if len(in.Others) == 0 {
		in.Others = []string{""}
	}
	data := map[string]any{"Title": "New intake call", "Referrals": referrals, "OtherReferral": other, "Context": contextToken(r), "CSRF": firstNonEmpty(r.Header.Get(modulekit.FrameSessionCSRFHeader), r.FormValue("csrf")), "Input": in, "Methods": methods, "Card": card, "Processor": processor, "Note": note, "Areas": areas, "Limit": limit, "Fees": fees, "FeeText": feeText, "DefaultAttorney": opts.DefaultAttorneyUserID}
	// An intake that already started says who holds it and where its card stands, so
	// nobody takes a second card for it.
	var holder sql.NullString
	var approved, unsettled bool
	if s.c.DB == nil {
		// A page drawn with no storage has no started intake to describe.
	} else if err := s.c.DB.QueryRowContext(r.Context(), `SELECT (SELECT principal FROM retry_workflows WHERE workflow_key=$1),
 EXISTS(SELECT 1 FROM card_intents i WHERE i.workflow_key=$1 AND NULLIF(i.result_json,'')::jsonb->>'status'='approved'),
 EXISTS(SELECT 1 FROM card_intents i WHERE i.workflow_key=$1 AND COALESCE(NULLIF(i.result_json,'')::jsonb->>'status','') NOT IN ('approved','declined')
 AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id) AND EXISTS(SELECT 1 FROM card_tokens t WHERE t.workflow_key=i.workflow_key))`, in.IdempotencyKey).Scan(&holder, &approved, &unsettled); err != nil {
		s.fail(w, r, err)
		return
	}
	// An admin may have settled a card attempt that never answered.
	var needsAdmin, closed bool
	if s.c.DB != nil {
		card, found, err := s.currentCard(r.Context(), in.IdempotencyKey)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		needsAdmin = found && card.unanswered()
		if found && card.Rejected {
			if err := s.c.DB.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM card_rejections WHERE intent_id=$1 AND code=$2)`, card.Intent, adminNoCharge).Scan(&closed); err != nil {
				s.fail(w, r, err)
				return
			}
		}
	}
	data["Started"] = holder.Valid || closed
	data["Others"] = holder.Valid && holder.String != "user:"+v.UserID
	data["CardApproved"], data["CardPending"] = approved, unsettled
	data["CardNeedsAdmin"], data["CardClosed"] = needsAdmin, closed
	status := http.StatusOK
	if problem != nil {
		var body map[string]any
		status, body = statusOf(problem)
		data["Problem"] = body["message"]
		data["Code"] = body["code"]
		data["Contacts"] = body["contacts"]
		data["Matters"] = body["matters"]
	}
	s.renderScreen(w, r, v, status, "phone", layoutPhone, "/phone-intake", data, true)
}

// phoneOptions are the choices the phone intake form offers. The form and GET
// /api/phone-intake/options read them here, so a bot sees what staff see.
type phoneOptions struct {
	PracticeAreas         []practiceArea `json:"practice_areas"`
	ReferralSources       []string       `json:"referral_sources"`
	SituationLength       int            `json:"situation_length"`
	DefaultAttorneyUserID string         `json:"default_attorney_user_id"`
	Formats               []string       `json:"formats"`
}

func (s *Server) phoneOptions(ctx context.Context, v viewer) (phoneOptions, error) {
	areas, err := s.activeStaffPracticeAreas(ctx, v.Token)
	if err != nil {
		return phoneOptions{}, err
	}
	st, err := s.settings(ctx)
	if err != nil {
		return phoneOptions{}, err
	}
	var referrals []string
	if err := json.Unmarshal([]byte(st["referral_sources_json"]), &referrals); err != nil {
		return phoneOptions{}, unprocessable("Set the referral source choices in Intake settings.", nil)
	}
	limit, err := s.intSetting(ctx, "situation_length")
	if err != nil {
		return phoneOptions{}, err
	}
	return phoneOptions{PracticeAreas: areas, ReferralSources: referrals, SituationLength: limit,
		DefaultAttorneyUserID: st["booking_attorney_user_id"], Formats: []string{"in_person", "video", "telephone"}}, nil
}

func (s *Server) phoneOptionsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	opts, err := s.phoneOptions(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, opts)
}
