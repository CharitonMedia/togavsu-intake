package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Optional staff notices never determine whether the client can finish intake.
// A failed notice releases its claim so a later retry can deliver it.
func (s *Server) alertIntakeFollowup(ctx context.Context, key, title, link string) {
	ctx = withoutPublicStep(context.WithoutCancel(ctx))
	id := "continuation:followup:" + key
	res, err := s.c.DB.ExecContext(ctx, `INSERT INTO outage_alerts(id,claimed_at) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, s.now())
	if err == nil {
		var n int64
		n, err = res.RowsAffected()
		if err == nil && n == int64(zero) {
			return
		}
	}
	if err == nil {
		err = s.call(ctx, http.MethodPost, "/api/v1/notifications", "", map[string]any{"kind": ID + ".followup", "title": title, "link": link, "recipient_roles": []string{"admin"}}, nil)
	}
	if err != nil {
		_, _ = s.c.DB.ExecContext(ctx, `DELETE FROM outage_alerts WHERE id=$1`, id)
		s.c.Log.Print("intake: staff follow-up notification failed; intake saved")
	}
}

func followupReason(err error) string {
	var ce *coreError
	if errors.As(err, &ce) {
		return fmt.Sprintf("Core returned %s (%d).", firstNonEmpty(ce.Code, "refused"), ce.Status)
	}
	return "Core could not complete the request."
}

// Keep the core public step on this invitation. Once core accepts the public
// operation, this same request can succeed without a module-side bypass.
func (s *Server) publicBookingFollowup(ctx context.Context, lead leadRow, p leadPayload) map[string]any {
	status, reason := portalNotMade, ""
	err := s.c.DB.QueryRowContext(ctx, `SELECT COALESCE(p.portal_status,'not_yet'),COALESCE(p.portal_reason,'') FROM leads l LEFT JOIN lead_portal_access p ON p.lead_id=l.id WHERE l.id=$1`, lead.ID).Scan(&status, &reason)
	if err == nil && status != portalMade {
		if err = s.grantPortal(ctx, "", lead.ID+":portal", lead.ContactID.String, p.Email); err == nil {
			status, reason = portalMade, ""
		} else {
			status = portalNotMade
			reason = followupReason(err) + " Give portal access from the contact."
		}
		_, err = s.c.DB.ExecContext(ctx, `INSERT INTO lead_portal_access(lead_id,portal_status,portal_reason) VALUES($1,$2,$3) ON CONFLICT (lead_id) DO UPDATE SET portal_status=EXCLUDED.portal_status,portal_reason=EXCLUDED.portal_reason`, lead.ID, status, reason)
	}
	if err != nil {
		s.c.Log.Print("intake: public portal outcome could not be saved")
	}
	link := "/modules/intake/tabs/start?lead=" + lead.ID
	if status != portalMade {
		s.alertIntakeFollowup(ctx, "portal:"+lead.ID, "Portal account not made. Give portal access from the contact.", link)
	}
	var event, method string
	var fee int
	err = s.c.DB.QueryRowContext(ctx, `SELECT calendar_event_id FROM bookings WHERE lead_id=$1`, lead.ID).Scan(&event)
	if err == nil {
		var terms continuationTerms
		var found bool
		terms, found, err = s.loadTerms(ctx, "public:"+lead.ID)
		if err == nil && !found {
			err = errors.New("booking has no saved fee decision")
		}
		method, fee = terms.Method, terms.Fee
	}
	mailStatus, mailReason := "not_yet", ""
	if err == nil {
		mailStatus, mailReason = s.consultationConfirmation(ctx, "", event, lead.ContactID.String, p.MatterID, method, fee, status, link)
	} else {
		s.c.Log.Print("intake: booked consultation follow-up lookup failed")
	}
	return map[string]any{"portal_status": status, "portal_reason": reason, "confirmation_status": mailStatus, "confirmation_reason": mailReason}
}

func (s *Server) consultationConfirmation(ctx context.Context, tok, event, contact, matter, method string, fee int, portal, staffLink string) (status, reason string) {
	// Mail is a documented service operation to parties of this matter. It has
	// its own optional mail:send approval and is not a public invitation.
	ctx = withoutPublicStep(ctx)
	status = "not_sent"
	defer func() {
		if _, err := s.c.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE booking_confirmations SET status=$2,reason=$3 WHERE calendar_event_id=$1`, event, status, reason); err != nil {
			s.c.Log.Print("intake: confirmation outcome could not be saved")
		}
		if status != "sent" {
			s.alertIntakeFollowup(ctx, "mail:"+event, "Consultation confirmation not sent. Contact the client and check Intake's mail permission and email settings.", staffLink)
		}
	}()
	if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO booking_confirmations(calendar_event_id) VALUES($1) ON CONFLICT DO NOTHING`, event); err != nil {
		reason = "The confirmation could not be recorded. Contact the client."
		return
	}
	var request string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT request_json,status,reason FROM booking_confirmations WHERE calendar_event_id=$1`, event).Scan(&request, &status, &reason); err != nil {
		status, reason = "not_sent", "The confirmation could not be read. Contact the client."
		return
	}
	if status == "sent" {
		return
	}
	status = "not_sent"
	if request == "" {
		var err error
		request, err = s.confirmationRequest(ctx, tok, event, contact, matter, method, fee, portal)
		if err != nil {
			reason = followupReason(err) + " Contact the client to confirm the appointment."
			return
		}
		if _, err = s.c.DB.ExecContext(ctx, `UPDATE booking_confirmations SET request_json=$2 WHERE calendar_event_id=$1 AND request_json=''`, event, request); err != nil {
			reason = "The confirmation could not be recorded. Contact the client."
			return
		}
	}
	var out struct {
		Results []struct {
			Status string `json:"status"`
		} `json:"results"`
	}
	err := s.callHdr(ctx, http.MethodPost, "/api/v1/mail/messages", tok, map[string]string{"Idempotency-Key": "intake-confirmation:" + event}, json.RawMessage(request), &out)
	if err != nil {
		reason = followupReason(err) + " Check Intake's mail permission and email settings, then contact the client."
		return
	}
	for _, r := range out.Results {
		if r.Status == "sent" {
			return "sent", ""
		}
	}
	return "not_sent", "Core did not send the confirmation. Check the contact's email and the firm's email settings, then contact the client."
}

func (s *Server) confirmationRequest(ctx context.Context, tok, event, contact, matter, method string, fee int, portal string) (string, error) {
	var firm firmProfile
	if err := s.call(ctx, http.MethodGet, "/api/v1/firm-profile", tok, nil, &firm); err != nil {
		return "", err
	}
	if strings.TrimSpace(firm.Name) == "" {
		return "", errors.New("firm name unavailable")
	}
	loc, err := time.LoadLocation(firm.TimeZone)
	if err != nil {
		return "", err
	}
	var start time.Time
	var format string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT starts_at,format FROM bookings WHERE calendar_event_id=$1`, event).Scan(&start, &format); err != nil {
		return "", err
	}
	location, _, err := s.calendarVideoLink(ctx, tok, event)
	if err != nil {
		return "", err
	}
	if location == "" {
		switch format {
		case "in_person":
			location = firstNonEmpty(firm.Address, "The firm will confirm the location.")
		case "telephone":
			location = "The firm will call you."
		case "video":
			location = firstNonEmpty(location, "The firm will send the video link.")
		}
	}
	paid := "no charge"
	if method == "card" || method == "check" || method == "cash" {
		paid = money(fee)
	}
	text := firm.Name + "\nConsultation Confirmed\nDate and time: " + start.In(loc).Format("Monday, January 2, 2006 at 3:04 PM MST") + " (" + loc.String() + ")\nFormat: " + strings.ReplaceAll(format, "_", " ") + "\nLocation: " + location + "\nAmount paid: " + paid + "."
	if method == "unpaid" {
		text += "\nThe consultation fee is due. The firm will contact you."
	}
	body := map[string]any{"subject": firm.Name + ": Consultation Confirmed", "text": text, "matter_id": matter, "to_contact_ids": []string{contact}}
	if portal == portalMade {
		body["link_path"] = "/portal/intake/questionnaire?matter_id=" + matter
	}
	raw, err := json.Marshal(body)
	return string(raw), err
}

func (s *Server) confirmationOutcome(ctx context.Context, event string) (string, string) {
	var status, reason string
	err := s.c.DB.QueryRowContext(ctx, `SELECT status,reason FROM booking_confirmations WHERE calendar_event_id=$1`, event).Scan(&status, &reason)
	if err != nil && err != sql.ErrNoRows {
		s.c.Log.Print("intake: confirmation outcome lookup failed")
	}
	return status, reason
}
