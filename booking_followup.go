package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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

// The caller holds the public workflow claim. Use this request's renewed core
// step, and only retry invitations whose core outcome is still unavailable.
func (s *Server) publicPortalInvitation(ctx context.Context, lead leadRow) (status, reason, mail, choose string) {
	status = portalDeferred
	err := s.c.DB.QueryRowContext(ctx, `SELECT p.portal_status,p.portal_reason,COALESCE(d.mail_status,'') FROM lead_portal_access p LEFT JOIN lead_portal_delivery d ON d.lead_id=p.lead_id WHERE p.lead_id=$1`, lead.ID).Scan(&status, &reason, &mail)
	if err != nil && err != sql.ErrNoRows {
		s.c.Log.Print("intake: public portal outcome could not be read")
		return "core_unavailable", "Portal outcome unavailable. Check the contact before giving access.", "", ""
	}
	if status == portalDeferred || status == "core_unavailable" {
		var out struct {
			Created    bool   `json:"created"`
			MailStatus string `json:"mail_status"`
			Choose     string `json:"choose_password_path"`
		}
		err = s.call(ctx, http.MethodPost, "/api/v1/client-access", "", map[string]string{"contact_id": lead.ContactID.String}, &out)
		status, reason, mail = "core_unavailable", "Core could not create portal access. Give portal access from the contact.", ""
		if err == nil && out.Created {
			status, mail, choose = "created", out.MailStatus, out.Choose
			reason = "Portal account created."
			if mail == "sent" {
				reason += " Sign-in details sent by the firm."
			} else {
				reason += " Invitation email not sent. Reset the password from the contact."
			}
		} else {
			var ce *coreError
			if errors.As(err, &ce) {
				switch ce.Code {
				case "conflict":
					status, reason = "conflict", "An account already exists or the email is in use. Check the contact and reset the password if the client needs help signing in."
					// The core answers the same code when this contact can already sign in
					// and when the email signs in someone else, who is not on this matter.
					if !strings.Contains(ce.Detail, "contact already has portal access") {
						status, reason = portalEmailInUse, emailInUseReason
					}
				case "validation", "validation_failed":
					status, reason = "validation", "No usable primary email. Add an email and give portal access from the contact."
				case "scope_denied", "not_found":
					status, reason = ce.Code, "Portal access not allowed. Check Intake's client access permission and give portal access from the contact."
				}
			}
		}
		saveErr := s.savePortalOutcome(ctx, lead.ID, status, reason, mail)
		if saveErr != nil {
			s.c.Log.Print("intake: public portal outcome could not be saved")
		}
	}
	if status != "created" || mail != "sent" {
		s.alertIntakeFollowup(ctx, "portal:"+lead.ID, reason, "/modules/intake/tabs/start?lead="+lead.ID)
	}
	return
}

// savePortalOutcome keeps whether a client got a portal account, and whether the core sent
// their sign-in details, together.
func (s *Server) savePortalOutcome(ctx context.Context, lead, status, reason, mail string) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO lead_portal_access(lead_id,portal_status,portal_reason) VALUES($1,$2,$3) ON CONFLICT(lead_id) DO UPDATE SET portal_status=EXCLUDED.portal_status,portal_reason=EXCLUDED.portal_reason`, lead, status, reason); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO lead_portal_delivery(lead_id,mail_status) VALUES($1,$2) ON CONFLICT(lead_id) DO UPDATE SET mail_status=EXCLUDED.mail_status`, lead, mail); err != nil {
		return err
	}
	return tx.Commit()
}

// approvedPortalAccess gives someone the firm said yes to their portal account, as the
// staff member who said it. The core lets a visitor's own page invite only a contact that
// same visit made, and this person books from a link. An account that is already there is
// left alone. Without one, booking goes on and staff are told then, as for any client.
func (s *Server) approvedPortalAccess(ctx context.Context, v viewer, lead, contact, email string, until time.Time) {
	var known bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM lead_portal_access WHERE lead_id=$1)`, lead).Scan(&known); err != nil || known {
		return
	}
	err := s.call(ctx, http.MethodGet, "/api/v1/client-access?contact_id="+url.QueryEscape(contact), v.Token, nil, nil)
	if !isStatus(err, http.StatusNotFound) {
		if err == nil {
			err = s.savePortalOutcome(ctx, lead, portalExisting, returningReason, "")
		}
		if err != nil {
			s.c.Log.Print("intake: portal access was not checked for an approved client")
		}
		return
	}
	var out struct {
		MailStatus string `json:"mail_status"`
		Choose     string `json:"choose_password_path"`
	}
	until = s.passwordLinkUntil(until)
	body := map[string]any{"contact_id": contact, "email": email, "choose_password_until": until.UTC()}
	err = s.callIdem(ctx, http.MethodPost, "/api/v1/client-access", v.Token, lead+":approved-portal", body, &out)
	if isStatus(err, http.StatusBadRequest) {
		// A core without this page refuses the field. They answer on the website.
		delete(body, "choose_password_until")
		err = s.callIdem(ctx, http.MethodPost, "/api/v1/client-access", v.Token, lead+":approved-portal-plain", body, &out)
	}
	if err == nil {
		err = s.savePortalOutcome(ctx, lead, "created", "Portal account created.", out.MailStatus)
	}
	if err == nil && out.Choose != "" {
		if sealErr := s.keepPasswordLink(ctx, lead, out.Choose, until); sealErr != nil {
			s.c.Log.Print("intake: the address to choose a password was not kept; the client answers on the website")
		}
	}
	if err != nil {
		s.c.Log.Print("intake: portal access was not made for an approved client")
	}
}

func (s *Server) publicBookingFollowup(ctx context.Context, lead leadRow, p leadPayload) map[string]any {
	status, reason, mail, choose := s.publicPortalInvitation(ctx, lead)
	link := "/modules/intake/tabs/start?lead=" + lead.ID
	var event, method string
	var fee int
	err := s.c.DB.QueryRowContext(ctx, `SELECT calendar_event_id FROM bookings WHERE lead_id=$1`, lead.ID).Scan(&event)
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
		mailStatus, mailReason = s.consultationConfirmation(ctx, "", event, lead.ContactID.String, p.MatterID, method, fee, status, link, mail)
	} else {
		s.c.Log.Print("intake: booked consultation follow-up lookup failed")
	}
	out := map[string]any{"portal_status": status, "portal_reason": reason, "portal_mail_status": mail, "confirmation_status": mailStatus, "confirmation_reason": mailReason}
	if choose == "" && status == "created" && (p.Free || p.SameDay != "") {
		choose = s.passwordLink(ctx, lead.ID)
	}
	if to := s.choosePassword(ctx, lead, p, choose); to != "" {
		out["choose_password_path"] = to
	} else if p.Again != "" && status == portalExisting {
		if err := s.ensurePublicQuestionnaire(ctx, lead, p); err != nil {
			s.c.Log.Print("intake: the questionnaire for the portal was not ready; the client answers on the website")
		} else {
			out["portal_path"] = portalQuestions(p.MatterID)
		}
	}
	return out
}

// choosePassword is where a client the core just gave access goes next: to choose their own
// password, and from there to their questionnaire in the portal, which takes documents. It
// is empty for a returning client, for a firm that turned this off, and on a core that has
// no such page; they answer on the website. The address works once and is never saved.
func (s *Server) choosePassword(ctx context.Context, lead leadRow, p leadPayload, path string) string {
	// Only a page of the core's own.
	if on, err := s.boolSetting(ctx, "password_after_booking"); err != nil || !on || !strings.HasPrefix(path, "/choose-password?") {
		return ""
	}
	if err := s.ensurePublicQuestionnaire(ctx, lead, p); err != nil {
		s.c.Log.Print("intake: the questionnaire for the portal was not ready; the client answers on the website")
		return ""
	}
	with := url.Values{"next": {portalQuestions(p.MatterID)}}
	if color, ok := strings.CutPrefix(string(s.publicFirmDetails(ctx).Color), firmColorMark); ok {
		with.Set("color", color) // the core's page then looks like the one they came from
	}
	return path + "&" + with.Encode()
}

func portalQuestions(matter string) string {
	return "/portal/intake/questionnaire?" + url.Values{"matter_id": {matter}}.Encode()
}

// publicBooked sends a visitor whose visit is booked to their questions, in the portal if
// they already sign in there.
func (s *Server) publicBooked(w http.ResponseWriter, r *http.Request, lead, token string, out map[string]any) {
	if to := firstNonEmpty(str(out, "choose_password_path"), str(out, "portal_path")); to != "" {
		publicGo(w, r, to)
		return
	}
	s.publicRedirect(w, r, "questionnaire", lead, token)
}

func (s *Server) consultationConfirmation(ctx context.Context, tok, event, contact, matter, method string, fee int, portal, staffLink string, portalMail ...string) (status, reason string) {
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
	mail := ""
	if len(portalMail) > zero {
		mail = portalMail[zero]
	}
	outcome := portal + ":" + mail
	if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO confirmation_delivery(calendar_event_id) VALUES($1) ON CONFLICT DO NOTHING`, event); err != nil {
		reason = "The confirmation could not be recorded. Contact the client."
		return
	}
	var request, savedOutcome string
	var uncertain bool
	var revision int
	if err := s.c.DB.QueryRowContext(ctx, `SELECT b.request_json,b.status,b.reason,d.portal_outcome,d.delivery_uncertain,d.request_revision FROM booking_confirmations b JOIN confirmation_delivery d USING(calendar_event_id) WHERE calendar_event_id=$1`, event).Scan(&request, &status, &reason, &savedOutcome, &uncertain, &revision); err != nil {
		status, reason = "not_sent", "The confirmation could not be read. Contact the client."
		return
	}
	if status == "sent" {
		return
	}
	status = "not_sent"
	// Resolve an uncertain old request before changing any content or key.
	// A definite non-delivery may then send the updated portal instructions.
	for attempt := zero; attempt < two; attempt++ {
		if request == "" || (!uncertain && savedOutcome != outcome) {
			var err error
			fresh, err := s.confirmationRequest(ctx, tok, event, contact, matter, method, fee, portal, mail)
			if err != nil {
				reason = followupReason(err) + " Contact the client to confirm the appointment."
				return
			}
			if request != "" {
				revision++
			}
			request, savedOutcome, uncertain = fresh, outcome, false
			if _, err = s.c.DB.ExecContext(ctx, `WITH body AS (UPDATE booking_confirmations SET request_json=$2 WHERE calendar_event_id=$1 RETURNING calendar_event_id) UPDATE confirmation_delivery SET portal_outcome=$3,delivery_uncertain=false,request_revision=$4 WHERE calendar_event_id IN (SELECT calendar_event_id FROM body)`, event, request, outcome, revision); err != nil {
				reason = "The confirmation could not be recorded. Contact the client."
				return
			}
		}
		if _, err := s.c.DB.ExecContext(ctx, `UPDATE confirmation_delivery SET delivery_uncertain=true WHERE calendar_event_id=$1`, event); err != nil {
			reason = "The confirmation could not be recorded. Contact the client."
			return
		}
		var out struct {
			Results []struct {
				Status string `json:"status"`
			} `json:"results"`
		}
		key := "intake-confirmation:" + event
		if revision > zero {
			key += ":" + strconvI(revision)
		}
		err := s.callHdr(ctx, http.MethodPost, "/api/v1/mail/messages", tok, map[string]string{"Idempotency-Key": key}, json.RawMessage(request), &out)
		if err != nil {
			var ce *coreError
			// Transport and server errors can hide a delivered message.
			if errors.As(err, &ce) && ce.Status >= http.StatusBadRequest && ce.Status < http.StatusInternalServerError && ce.Code != "idempotency_conflict" {
				_, _ = s.c.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE confirmation_delivery SET delivery_uncertain=false WHERE calendar_event_id=$1`, event)
			}
			reason = followupReason(err) + " Check Intake's mail permission and email settings, then contact the client."
			return
		}
		for _, r := range out.Results {
			if r.Status == "sent" {
				return "sent", ""
			}
		}
		// Core has definitively answered that this keyed request sent nothing.
		if _, err := s.c.DB.ExecContext(ctx, `UPDATE confirmation_delivery SET delivery_uncertain=false WHERE calendar_event_id=$1`, event); err != nil {
			reason = "The confirmation outcome could not be recorded. Contact the client."
			return
		}
		uncertain = false
		if savedOutcome == outcome {
			break
		}
	}
	return "not_sent", "Core did not send the confirmation. Check the contact's email and the firm's email settings, then contact the client."
}

func (s *Server) confirmationRequest(ctx context.Context, tok, event, contact, matter, method string, fee int, portal, portalMail string) (string, error) {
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
	var payload sql.NullString
	if err := s.c.DB.QueryRowContext(ctx, `SELECT b.starts_at,b.format,l.payload_json FROM bookings b LEFT JOIN leads l ON l.id=b.lead_id WHERE b.calendar_event_id=$1`, event).Scan(&start, &format, &payload); err != nil {
		return "", err
	}
	var person leadPayload
	if payload.Valid {
		if err := json.Unmarshal([]byte(payload.String), &person); err != nil {
			return "", err
		}
	}
	words := s.clientWords(ctx, map[string]string{"firm": firm.Name, "first": person.First})
	location, _, err := s.calendarVideoLink(ctx, tok, event)
	if err != nil {
		return "", err
	}
	if location == "" {
		switch format {
		case "in_person":
			location = firstNonEmpty(firm.Address, "We'll confirm where with you.")
		case "telephone":
			location = "We'll call you."
		case "video":
			location = firstNonEmpty(location, "We'll send you the video link.")
		}
	}
	paid := "no charge"
	if method == "unpaid" {
		paid = "none yet"
	}
	if method == "card" || method == "check" || method == "cash" {
		paid = money(fee)
	}
	said := strings.ReplaceAll(format, "_", " ")
	if format == "video" {
		said = videoWord(words)
	}
	greeting := "Hello,"
	if person.First != "" {
		greeting = "Hi " + person.First + ","
	}
	text := greeting + "\n\n" + words["mail_opening"] + "\n\nDate and time: " + start.In(loc).Format("Monday, January 2, 2006 at 3:04 PM MST") + " (" + loc.String() + ")\nFormat: " + said + "\nLocation: " + location + "\nAmount paid: " + paid + "."
	if method == "unpaid" {
		text += "\nThe consultation fee is due. We'll contact you about it."
	}
	switch {
	case portal == "created" && portalMail == "sent":
		text += "\n\nYour sign-in details arrive in a separate email from the firm."
	case portal == "created":
		text += "\n\nWe'll help you sign in to our client portal."
	case portal == portalExisting:
		text += "\n\nYou can see this matter in our client portal. Sign in with your usual email. If you haven't signed in before, we'll help you."
	case portal == portalEmailInUse:
		text += "\n\nWe'll contact you about signing in to our client portal."
	}
	text += "\n\n" + words["mail_closing"] + "\n\n" + firm.Name
	if firm.Phone != "" {
		text += "\n" + showPhone(firm.Phone)
	}
	body := map[string]any{"subject": firm.Name + ": Consultation Confirmed", "text": text, "matter_id": matter, "to_contact_ids": []string{contact}}
	if portal == portalMade || portal == "created" || portal == "conflict" || portal == portalExisting {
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
