package intake

import (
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

	s.render(w, http.StatusOK, "home", map[string]any{
		"Title": "Intake", "Context": contextToken(r), "CSRF": r.Header.Get(modulekit.FrameSessionCSRFHeader), "Message": r.URL.Query().Get("message"),
		"Leads": leads, "Next": staffHomeURL(v.Token, next), "Submitted": submitted, "Flags": flags,
	})
}

func (s *Server) phonePage(w http.ResponseWriter, r *http.Request, v viewer) {
	in := phoneRequest{IdempotencyKey: newID(), Method: "check", Format: "in_person"}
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
	data := map[string]any{"Title": "Intake call saved", "Context": contextToken(r), "CSRF": r.Header.Get(modulekit.FrameSessionCSRFHeader), "Call": view, "ID": row.ID, "Portal": view["message"], "Retry": view["retry"], "Deferred": row.Portal == portalDeferred, "Payment": paymentLabel(row.Method), "Paid": row.PaymentID.Valid, "Declined": row.Decline != ""}
	var contact coreContact
	if err := s.call(r.Context(), http.MethodGet, "/api/v1/contacts/"+url.PathEscape(row.ContactID), v.Token, nil, &contact); err != nil {
		s.fail(w, r, err)
		return
	}
	data["Caller"] = contact.label()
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
	s.render(w, http.StatusOK, "phone_detail", data)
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
	if isInputCode(problem, "card_declined") {
		// A confirmed decline charged nothing. Staff can correct this form or
		// choose another method without changing the original payment attempt.
		in.IdempotencyKey = newID()
	}
	areas, err := s.practiceAreas(r.Context(), v.Token)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st, err := s.settings(r.Context())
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
	fees := map[string]any{}
	for _, area := range areas {
		normal, e1 := (feeLookup{s, v.Token, area.ID, ""}).feeFor(r.Context(), false)
		urgent, e2 := (feeLookup{s, v.Token, area.ID, ""}).feeFor(r.Context(), true)
		msg := ""
		if e1 != nil || e2 != nil {
			msg = "Set valid consult fees in Admin > Modules > Intake settings."
		}
		fees[area.ID] = map[string]any{"standard": normal, "emergency": urgent, "message": msg}
	}
	var hosted hostedConfig
	cardFees := map[string]int{}
	if processor == coreLawPay {
		hosted, _ = s.hostedFields(r.Context(), v.Token)
		cardFees["standard"], _ = (feeLookup{s, v.Token, "", processor}).feeFor(r.Context(), false)
		cardFees["emergency"], _ = (feeLookup{s, v.Token, "", processor}).feeFor(r.Context(), true)
	}
	var referrals []string
	if err := json.Unmarshal([]byte(st["referral_sources_json"]), &referrals); err != nil {
		s.fail(w, r, unprocessable("Set the referral source choices in Intake settings.", nil))
		return
	}
	other := in.Referral
	for _, referral := range referrals {
		if referral == in.Referral {
			other = ""
		}
	}
	limit, err := s.intSetting(r.Context(), "situation_length")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(in.Others) == 0 {
		in.Others = []string{""}
	}
	data := map[string]any{"Title": "New intake call", "Referrals": referrals, "OtherReferral": other, "Context": contextToken(r), "CSRF": firstNonEmpty(r.Header.Get(modulekit.FrameSessionCSRFHeader), r.FormValue("csrf")), "Input": in, "BillingAddress": r.FormValue("billing_address"), "BillingZIP": r.FormValue("billing_zip"), "ExpMonth": r.FormValue("exp_month"), "ExpYear": r.FormValue("exp_year"), "Methods": methods, "Card": card, "Processor": processor, "Note": note, "Areas": areas, "Limit": limit, "Fees": fees, "Hosted": hosted, "CardFees": cardFees, "DefaultAttorney": st["booking_attorney_user_id"]}
	status := http.StatusOK
	if problem != nil {
		var body map[string]any
		status, body = statusOf(problem)
		data["Problem"] = body["message"]
		data["Code"] = body["code"]
		data["Contacts"] = body["contacts"]
		data["Matters"] = body["matters"]
	}
	s.render(w, status, "phone", data)
}
