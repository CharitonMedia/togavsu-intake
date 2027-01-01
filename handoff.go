package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Contract requests come only through the signed core broker. The forwarded
// context is verified for Intake, with the live consumer/provider link intact.
func (s *Server) startFromCall(w http.ResponseWriter, r *http.Request) {
	raw, err := readBody(r, int64(mbBytes))
	if err != nil {
		handoffError(w, "invalid_input", "The request is not readable.")
		return
	}
	sender, err := modulekit.VerifyWebhookSender(s.c.WebhookSecret, r.Header, raw, s.now(), s.skew())
	if err != nil || sender == "core" || sender != r.Header.Get("X-Togavsu-Contract-Consumer") || r.Header.Get("X-Togavsu-Contract") != "intake.handoff.v1" || r.Header.Get("X-Togavsu-Contract-Operation") != "start_from_call" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "bad_signature"})
		return
	}
	vr := (&http.Request{Header: r.Header, URL: &url.URL{}}).WithContext(r.Context())
	v, err := s.viewer(vr)
	if err != nil || !v.firm() {
		handoffError(w, "not_allowed", "You may not create intake leads.")
		return
	}
	var req struct {
		RequestID string `json:"request_id"`
		Input     struct {
			CallID  string  `json:"call_id"`
			Phone   string  `json:"phone_number"`
			Contact *string `json:"contact_id"`
			Matter  *string `json:"matter_id"`
		} `json:"input"`
	}
	if json.Unmarshal(raw, &req) != nil || req.RequestID == "" || req.Input.CallID == "" || !handoffPhone.MatchString(req.Input.Phone) {
		handoffError(w, "invalid_input", "Supply request_id, call_id and an E.164 phone number.")
		return
	}
	if req.Input.Contact != nil && *req.Input.Contact == "" || req.Input.Matter != nil && *req.Input.Matter == "" {
		handoffError(w, "invalid_input", "Linked record ids must be core ids or null.")
		return
	}
	input := map[string]any{"phone": req.Input.Phone}
	contact, matter := "", ""
	if req.Input.Contact != nil {
		contact = *req.Input.Contact
		input["contact_id"] = contact
	}
	if req.Input.Matter != nil {
		matter = *req.Input.Matter
		input["matter_id"] = matter
	}
	if err := s.handoffLinks(r.Context(), v, contact, matter); err != nil {
		s.handoffFailure(w, err)
		return
	}
	tx, err := s.c.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.handoffFailure(w, err)
		return
	}
	defer tx.Rollback()
	// Serialize envelope replay and call identity across processes, atomically
	// committing the lead, call mapping and response before acknowledging success.
	for _, key := range []string{"intake-handoff-request:" + req.RequestID, "intake-handoff-call:" + req.Input.CallID} {
		if _, err = tx.ExecContext(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1))`, key); err != nil {
			s.handoffFailure(w, err)
			return
		}
	}
	var result string
	err = tx.QueryRowContext(r.Context(), `SELECT result_json FROM handoff_requests WHERE request_id=$1`, req.RequestID).Scan(&result)
	replayed := err == nil
	if err != nil && err != sql.ErrNoRows {
		s.handoffFailure(w, err)
		return
	}
	if err == sql.ErrNoRows {
		var id, phone string
		err = tx.QueryRowContext(r.Context(), `SELECT h.lead_id,l.payload_json::jsonb->>'phone' FROM phone_handoffs h JOIN leads l ON l.id=h.lead_id WHERE call_id=$1`, req.Input.CallID).Scan(&id, &phone)
		created := err == sql.ErrNoRows
		if err != nil && !created {
			s.handoffFailure(w, err)
			return
		}
		if created {
			id, phone = newID(), req.Input.Phone
			payload, _ := json.Marshal(input)
			_, err = tx.ExecContext(r.Context(), `WITH born AS (INSERT INTO continuation_births(workflow_key) VALUES ('public:' || $1)) INSERT INTO leads(id,contact_id,matter_id,source,step_reached,payload_json,created_at,updated_at) VALUES ($1,NULLIF($2,''),NULLIF($3,''),'phone','lead',$4,$5,$5)`, id, contact, matter, string(payload), s.now())
			if err == nil {
				_, err = tx.ExecContext(r.Context(), `INSERT INTO phone_handoffs(call_id,lead_id) VALUES ($1,$2)`, req.Input.CallID, id)
			}
			if err != nil {
				s.handoffFailure(w, err)
				return
			}
		}
		body, _ := json.Marshal(map[string]any{"lead_id": id, "phone_number": phone, "created": created, "navigate": map[string]any{"module": ID, "tab": "start", "params": map[string]string{"lead": id}}})
		result = string(body)
		if _, err = tx.ExecContext(r.Context(), `INSERT INTO handoff_requests(request_id,result_json) VALUES ($1,$2)`, req.RequestID, result); err != nil {
			s.handoffFailure(w, err)
			return
		}
	}
	var response struct {
		Lead string `json:"lead_id"`
	}
	if err = json.Unmarshal([]byte(result), &response); err != nil {
		s.handoffFailure(w, err)
		return
	}
	// A retry must not expose a lead that has since become inaccessible.
	var storedContact, storedMatter sql.NullString
	if err = tx.QueryRowContext(r.Context(), `SELECT contact_id,matter_id FROM leads WHERE id=$1`, response.Lead).Scan(&storedContact, &storedMatter); err != nil {
		s.handoffFailure(w, err)
		return
	}
	if err = s.handoffLinks(r.Context(), v, storedContact.String, storedMatter.String); err != nil {
		s.handoffFailure(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		s.handoffFailure(w, err)
		return
	}
	if replayed {
		// The handoff contract specifically requires created=false on every
		// repeat, including an envelope replay. All lead/navigation fields stay
		// bound to the original request and call id.
		var response map[string]any
		if err = json.Unmarshal([]byte(result), &response); err != nil {
			s.handoffFailure(w, err)
			return
		}
		response["created"] = false
		raw, err := json.Marshal(response)
		if err != nil {
			s.handoffFailure(w, err)
			return
		}
		result = string(raw)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": json.RawMessage(result)})
}

var handoffPhone = regexp.MustCompile(`^\+[1-9][0-9]{1,14}$`)

func handoffError(w http.ResponseWriter, code, message string) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": map[string]string{"code": code, "message": message}})
}

func (s *Server) handoffFailure(w http.ResponseWriter, err error) {
	var ce *coreError
	if errors.As(err, &ce) {
		switch ce.Status {
		case http.StatusNotFound, http.StatusForbidden, http.StatusUnauthorized:
			handoffError(w, "not_allowed", "You may not access this intake lead or its linked records.")
			return
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			handoffError(w, "invalid_input", "The linked record is not valid.")
			return
		}
	}
	handoffError(w, "unavailable", "Intake is unavailable. Retry the same request.")
}

func (s *Server) handoffLinks(ctx context.Context, v viewer, contact, matter string) error {
	if contact != "" {
		if err := s.call(ctx, http.MethodGet, "/api/v1/contacts/"+url.PathEscape(contact), v.Token, nil, nil); err != nil {
			return err
		}
	}
	if matter != "" {
		return s.matterVisible(ctx, v.Token, matter)
	}
	return nil
}

func (s *Server) leadView(ctx context.Context, v viewer, id string) (map[string]any, error) {
	lead, err := s.loadLead(ctx, id)
	if err != nil {
		return nil, err
	}
	var matter sql.NullString
	if err := s.c.DB.QueryRowContext(ctx, `SELECT matter_id FROM leads WHERE id=$1`, id).Scan(&matter); err != nil {
		return nil, err
	}
	if err := s.handoffLinks(ctx, v, lead.ContactID.String, matter.String); err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(lead.Payload), &payload); err != nil {
		return nil, err
	}
	caller := parsePhone(payload)
	name := firstNonEmpty(caller.First+" "+caller.Last, caller.Phone, "Caller details not entered")
	out := map[string]any{"name": name, "lead_id": lead.ID, "phone": payload["phone"], "contact_id": lead.ContactID.String, "matter_id": matter.String, "source": lead.Source, "step": lead.Step}
	for _, field := range []string{"street_address", "city", "region", "postal_code", "referral_source", "date_of_birth", "other_party_date_of_birth", "other_party_address"} {
		if value := str(payload, field); value != "" {
			out[field] = value
		}
	}
	var portal, reason string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT COALESCE(p.portal_status,'not_yet'),COALESCE(p.portal_reason,'') FROM leads l LEFT JOIN lead_portal_access p ON p.lead_id=l.id WHERE l.id=$1`, id).Scan(&portal, &reason); err != nil {
		return nil, err
	}
	out["portal_status"], out["portal_reason"] = portal, reason
	var portalMail string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT mail_status FROM lead_portal_delivery WHERE lead_id=$1`, id).Scan(&portalMail); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	out["portal_mail_status"] = portalMail
	var addressStatus, addressReason string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT address_status,address_reason FROM lead_contact_details WHERE lead_id=$1`, id).Scan(&addressStatus, &addressReason); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	out["address_status"], out["address_reason"] = addressStatus, addressReason
	var booking string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT calendar_event_id FROM bookings WHERE lead_id=$1`, id).Scan(&booking); err == nil {
		out["confirmation_status"], out["confirmation_reason"] = s.confirmationOutcome(ctx, booking)
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	if lead.ContactID.Valid {
		var c coreContact
		if err := s.call(ctx, http.MethodGet, "/api/v1/contacts/"+url.PathEscape(lead.ContactID.String), v.Token, nil, &c); err != nil {
			return nil, err
		}
		out["contact_name"] = c.label()
		out["name"] = c.label()
	}
	if matter.Valid {
		var m coreMatter
		if err := s.call(ctx, http.MethodGet, "/api/v1/matters/"+url.PathEscape(matter.String), v.Token, nil, &m); err != nil {
			return nil, err
		}
		out["matter_name"] = m.Name
		out["matter_number"] = m.Number
	}
	var event string
	err = s.c.DB.QueryRowContext(ctx, `SELECT calendar_event_id FROM bookings WHERE lead_id=$1 AND format='video'`, id).Scan(&event)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err == nil {
		link, message, err := s.bookingVideoStatus(ctx, v.Token, id, event)
		if err != nil {
			var ce *coreError
			var calendarErr *calendarReadError
			if isCode(err, "scope_denied") {
				out["video_message"] = "Calendar details are unavailable because Intake does not have permission to read the calendar."
			} else if errors.As(err, &ce) || errors.As(err, &calendarErr) {
				out["video_message"] = "Calendar details are unavailable. Try again later."
			} else {
				return nil, err
			}
		} else {
			out["video_join_url"], out["video_message"] = link, message
		}
	}
	return out, nil
}

func (s *Server) leadAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	out, err := s.leadView(r.Context(), v, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	abandoned, err := s.abandonedFor(r.Context(), v, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out["booking_abandoned"] = abandoned != nil
	card, err := s.leadCardFor(r.Context(), v, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if card != nil {
		out["card"] = card
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) leadPage(w http.ResponseWriter, r *http.Request, v viewer) {
	if r.URL.Query().Get("lead") == "" {
		s.homePage(w, r, v)
		return
	}
	out, err := s.leadView(r.Context(), v, r.URL.Query().Get("lead"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	abandoned, err := s.abandonedFor(r.Context(), v, r.URL.Query().Get("lead"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	card, err := s.leadCardFor(r.Context(), v, r.URL.Query().Get("lead"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderScreen(w, r, v, http.StatusOK, "lead", layoutLead, r.URL.Path, map[string]any{"Title": "Intake lead", "Lead": out, "Context": v.Token, "CSRF": r.Header.Get(modulekit.FrameSessionCSRFHeader), "Message": r.URL.Query().Get("message"), "Abandoned": abandoned, "Card": card, "CallURL": Prefix + "/phone-intake?" + url.Values{"context": {v.Token}, "lead": {r.URL.Query().Get("lead")}}.Encode()}, false)
}
