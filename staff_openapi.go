package intake

import "strings"

type staffSchema = map[string]any

func staffObject(properties staffSchema, required ...string) staffSchema {
	s := staffSchema{"type": "object", "properties": properties}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}
func staffArray(item staffSchema) staffSchema { return staffSchema{"type": "array", "items": item} }
func staffString() staffSchema                { return staffSchema{"type": "string"} }
func staffBool() staffSchema                  { return staffSchema{"type": "boolean"} }
func staffInt() staffSchema                   { return staffSchema{"type": "integer"} }
func staffResponse(description string, schema staffSchema) staffSchema {
	return staffSchema{"description": description, "content": staffSchema{"application/json": staffSchema{"schema": schema}}}
}
func staffParameter(name, where, description string, schema staffSchema) staffSchema {
	return staffSchema{"name": name, "in": where, "description": description, "schema": schema}
}

// Staff schema additions are separate from the forms/public endpoint schemas.
func staffOperation(rt route, op map[string]any, params []map[string]any) {
	text := staffString()
	boolean := staffBool()
	integer := staffInt()
	pick := staffObject(staffSchema{"id": text, "name": text, "number": text}, "id", "name")
	errorSchema := staffObject(staffSchema{"code": text, "message": text, "contacts": staffArray(pick), "matters": staffArray(pick), "amount_cents": staffSchema{"type": []string{"integer", "null"}}, "enabled": boolean}, "code", "message")
	deadline := staffSchema{"type": "string", "enum": deadlineOrder, "description": "How close the person's own deadline is. An estimate from their answers."}
	conflict := staffObject(staffSchema{"name": text, "matched_record_type": text, "matched_id": text, "score": integer}, "name")
	call := staffObject(staffSchema{"id": text, "contact_id": text, "matter_id": staffSchema{"type": []string{"string", "null"}}, "payment_method": text, "payment_id": text, "calendar_event_id": text, "confirmation_status": text, "confirmation_reason": text, "portal_status": staffSchema{"type": "string", "enum": []string{"made", "not_made", "not_yet", "existing", "turned_off", ""}}, "message": text, "retry": text, "idempotency_key": text, "forced": boolean, "replayed": boolean, "declined": boolean, "decline": staffObject(staffSchema{"method": text, "outcome": text, "amount_cents": integer}), "conflict_hits": staffObject(staffSchema{"names": staffArray(text), "hits": staffArray(conflict)}), "video_join_url": text, "video_message": text}, "id", "contact_id", "payment_method", "portal_status")
	stamp := staffSchema{"type": "string", "format": "date-time"}
	leadCard := staffObject(staffSchema{"lead_id": text, "name": text, "matter_id": text, "contact_id": text, "amount_cents": integer, "amount": text, "state": staffSchema{"type": "string", "enum": []string{"pending", "charge_confirmed"}, "description": "pending: the built-in LawPay attempt has no final answer; an admin records what LawPay shows. charge_confirmed: an admin confirmed the charge; finish the booking to record the payment."}, "lawpay_transaction_id": text, "can_record_card_outcome": boolean, "appointment_date": text, "appointment_time": text, "last_activity_at": stamp, "date": text, "url": text}, "lead_id", "name", "amount_cents", "state", "can_record_card_outcome", "url")
	outcomeRequest := staffObject(staffSchema{"outcome": staffSchema{"type": "string", "enum": []string{"no_charge", "charged"}, "description": "What LawPay shows for this attempt. no_charge closes it as a card rejection. charged needs lawpay_transaction_id."}, "lawpay_transaction_id": staffSchema{"type": "string", "description": "The LawPay transaction ID of the charge. Required for charged. An ID already on another payment is refused with 409 transaction_in_use."}}, "outcome")
	outcomeRequest["description"] = "Admins only. For a built-in LawPay card attempt with no final answer. Check LawPay first. The same outcome sent again answers the saved one with replayed true; a different one is refused with 409 card_outcome_recorded."
	lead := staffObject(staffSchema{"lead_id": text, "name": text, "phone": text, "contact_id": text, "contact_name": text, "matter_id": text, "matter_name": text, "matter_number": text, "source": text, "step": text, "video_join_url": text, "video_message": text, "street_address": text, "city": text, "region": text, "postal_code": text, "referral_source": text, "other_party_date_of_birth": staffSchema{"type": "string", "format": "date"}, "other_party_address": text, "date_of_birth": staffSchema{"type": "string", "format": "date"}, "portal_status": text, "portal_reason": text, "portal_mail_status": text, "address_status": text, "address_reason": text, "confirmation_status": text, "confirmation_reason": text, "booking_abandoned": boolean, "card": leadCard}, "lead_id", "source", "step")
	item := staffObject(staffSchema{"id": text, "kind": staffSchema{"type": "string", "enum": []string{"call", "lead"}}, "name": text, "practice_area": text, "source": text, "date": text, "created_at": staffSchema{"type": "string", "format": "date-time"}, "status": text, "status_label": text, "step": text, "fee_status": text, "conflict_hits": staffSchema{"type": []string{"object", "array"}}, "url": text, "declined_attempts": integer, "rejected_attempts": integer, "approval_pending": boolean, "card_rejection_unresolved": boolean}, "id", "kind", "name", "status", "url")
	saved := staffObject(staffSchema{"idempotency_key": text, "first_name": text, "last_name": text, "email": text, "phone": text, "practice_area_id": text, "referral_source": text, "situation": text, "emergency": boolean, "notes": text, "others": staffArray(text), "contact_id": text, "new_contact": boolean, "attach_matter_id": text, "force_matter": boolean, "format": text, "date": text, "time": text, "attorney_user_id": text, "method": text, "appointment_choice": staffSchema{"type": "string", "enum": []string{"none", "book"}}}, "idempotency_key", "first_name", "last_name", "email", "phone", "practice_area_id")
	saved["description"] = "The details as entered, in the shape POST /api/phone-intake takes. Send them back with the same idempotency_key to finish the intake. For a card with no approval yet, add the quoted amount and a new payment_token: the token and amount are never saved."
	unfinished := staffObject(staffSchema{"id": text, "idempotency_key": text, "name": text, "practice_area_id": text, "practice_area": text, "payment_method": text, "payment_label": text, "started_by_user_id": text, "held_by_user_id": text, "held_by_name": text, "mine": boolean, "created_at": stamp, "updated_at": stamp, "date": text, "card": staffSchema{"type": "string", "enum": []string{"none", "approved", "pending"}, "description": "approved: saving again never charges the card again. pending: the attempt has no final answer; only the person holding the intake can retry it, and for built-in LawPay an admin records what LawPay shows."}, "can_dismiss": boolean, "card_processor": text, "card_needs_admin": boolean, "can_record_card_outcome": boolean, "card_outcome": staffSchema{"type": "string", "enum": []string{"", "no_charge", "charged"}, "description": "What an admin recorded for the current card attempt, if anything."}, "lawpay_transaction_id": text, "contact_id": text, "matter_id": text, "url": text, "details": saved}, "id", "idempotency_key", "name", "card", "can_dismiss", "url", "details")
	abandoned := staffObject(staffSchema{"lead_id": text, "name": text, "matter_id": text, "contact_id": text, "calendar_event_id": text, "starts_at": stamp, "ends_at": stamp, "appointment": text, "last_activity_at": stamp, "date": text, "url": text}, "lead_id", "name", "starts_at", "last_activity_at", "url")
	var response, request staffSchema
	switch rt.Path {
	case "/api/settings/status":
		response = staffObject(staffSchema{"practice_areas_available": boolean, "message": text, "consult_fees_available": boolean, "consult_fees_message": text, "consult_fees": staffObject(staffSchema{"enabled": boolean, "standard_cents": staffSchema{"type": []string{"integer", "null"}}, "emergency_cents": staffSchema{"type": []string{"integer", "null"}}, "currency": text})}, "practice_areas_available", "message", "consult_fees")
	case "/api/client-words":
		word := staffObject(staffSchema{"key": text, "page": text, "label": text, "default": text, "words": staffSchema{"type": "string", "description": "What the firm wrote. Empty means clients read the default."}, "long": boolean}, "key", "page", "label", "default", "words")
		response = staffObject(staffSchema{"data": staffArray(word)}, "data")
		if rt.Method == "POST" {
			texts := staffSchema{}
			for _, w := range clientWordList {
				texts[w.Key] = staffSchema{"type": "string", "description": w.Page + ": " + w.Label}
			}
			request = staffObject(texts)
			response = staffObject(staffSchema{"saved": boolean, "message": text}, "saved")
		}
	case "/api/client-areas":
		fields := staffSchema{"practice_area_id": text, "title": text, "about": text, "place": integer, "other_party": staffSchema{"type": "boolean", "description": "Ask for the other party's name, which is then required, and their date of birth and address."}, "hidden": boolean}
		if rt.Method == "POST" {
			request = staffObject(fields, "practice_area_id")
			response = staffObject(staffSchema{"practice_area_id": text, "saved": boolean}, "practice_area_id", "saved")
			break
		}
		fields["practice_area"], fields["suggested_about"] = text, text
		response = staffObject(staffSchema{"data": staffArray(staffObject(fields, "practice_area_id", "practice_area"))}, "data")
	case "/api/review-areas":
		area := staffSchema{"practice_area_id": text, "practice_area": text, "form_id": staffSchema{"type": "string", "description": "The form about the case. Empty when visitors pick a time straight away."}, "form_name": text}
		words := staffSchema{"practice_area_id": text, "form_id": staffSchema{"type": "string", "description": "A form that isn't archived. Empty stops reading this area's cases first."}}
		for field, about := range map[string]string{"intro": "Shown above the form.", "received": "Shown once the case is sent.", "arrival": "The email that tells the person their case arrived.", "invitation": "Opens the email sent when the firm accepts, above the link.", "decline": "The email that declines a case. {help} becomes the address of the page below; a paragraph that holds it is left out while that page is empty.", "decline_subject": "The subject of that email.", "help_title": "The heading of a public page with other places to turn.", "help_body": "What that page says."} {
			area[field], words[field] = text, staffSchema{"type": "string", "description": about + " Empty uses Intake's own words. An empty line starts a new paragraph."}
		}
		for field, about := range map[string]string{"deadline_date": "The date question a person's own deadline runs from, such as the day of a decision. Empty sorts cases by the longest wait.", "deadline_kind": "A question with set answers that changes how long they have.", "deadline_rules": "How long they have: 120 days, or one answer on each line, such as Regional Office = 1 year."} {
			area[field], words[field] = text, staffSchema{"type": "string", "description": about}
		}
		if rt.Method == "GET" {
			response = staffObject(staffSchema{"data": staffArray(staffObject(area))}, "data")
		} else {
			request, response = staffObject(words, "practice_area_id"), staffObject(staffSchema{"practice_area_id": text, "form_id": text}, "practice_area_id", "form_id")
		}
	case "/api/case-reviews":
		response = staffObject(staffSchema{"data": staffArray(staffObject(staffSchema{"lead_id": text, "name": text, "practice_area": text, "submitted_at": stamp, "date": text, "url": text, "deadline": deadline, "deadline_label": text, "deadline_on": text, "deadline_date": text}, "lead_id", "name", "submitted_at", "url"))}, "data")
	case "/api/same-day-requests":
		response = staffObject(staffSchema{"data": staffArray(staffObject(staffSchema{"lead_id": text, "name": text, "phone": text, "email": text, "situation": text, "others": staffArray(text), "asked_at": stamp, "date": text}, "lead_id", "name", "asked_at"))}, "data")
	case "/api/same-day-requests/{id}/approve":
		request = staffObject(staffSchema{})
		response = staffObject(staffSchema{"lead_id": text, "state": text, "sent": boolean, "link": staffSchema{"type": "string", "description": "The link that was emailed, good until midnight. It lets its holder book today, so give it to no one else."}, "matter_id": text, "message": text}, "lead_id", "state", "sent", "message")
	case "/api/same-day-requests/{id}/decline":
		request = staffObject(staffSchema{})
		response = staffObject(staffSchema{"lead_id": text, "state": text, "message": text}, "lead_id", "state", "message")
	case "/api/case-reviews/{id}":
		response = staffObject(staffSchema{"lead_id": text, "state": staffSchema{"type": "string", "enum": []string{reviewOpen, reviewWaiting, reviewAccepted, reviewDeclined}}, "name": text, "email": text, "phone": text, "situation": text, "others": staffArray(text), "note": text, "matter_id": text, "mail_status": text, "booked": boolean, "submitted_at": stamp, "link_expires_at": stamp, "decline_text": text, "decline_subject": text, "deadline": deadline, "deadline_label": text, "deadline_on": text, "deadline_date": text, "conflict_hits": staffArray(conflict), "sections": staffArray(staffObject(staffSchema{"title": text, "answers": staffArray(staffObject(staffSchema{"question_id": text, "label": text, "answer": text}))}))}, "lead_id", "state", "name")
	case "/api/case-reviews/{id}/accept":
		request = staffObject(staffSchema{"conflicts_checked": staffSchema{"type": "boolean", "description": "Send true once a person read the possible conflicts and the firm can take the case. Without it a case with conflict hits is not accepted and nothing is sent."}})
		response = staffObject(staffSchema{"lead_id": text, "state": text, "sent": boolean, "link": staffSchema{"type": "string", "description": "The link that was emailed. It lets its holder pick a time, so give it to no one else."}, "matter_id": text, "contact_id": text, "conflict_hits": staffArray(conflict), "message": text}, "lead_id", "state", "sent", "message")
	case "/api/case-reviews/{id}/decline":
		request = staffObject(staffSchema{"note": staffSchema{"type": "string", "description": "Why, for the firm only."}, "email": staffSchema{"type": "boolean", "description": "Send true to email the person the firm's words for declining. Otherwise nothing is sent. On a declined case whose email did not go, true tries it again."}})
		response = staffObject(staffSchema{"lead_id": text, "state": text, "sent": boolean, "matter_id": text, "message": text}, "lead_id", "state", "message")
	case "/api/public-preview":
		request = staffObject(staffSchema{})
		response = staffObject(staffSchema{"url": text, "expires_at": stamp}, "url", "expires_at")
	case "/api/phone-intake":
		response = call
		request = staffObject(staffSchema{"idempotency_key": text, "quoted_standard_cents": integer, "quoted_emergency_cents": integer, "first_name": text, "last_name": text, "email": staffSchema{"type": "string", "format": "email"}, "phone": text, "practice_area_id": text, "referral_source": text, "referral_other": text, "appointment_choice": staffSchema{"type": "string", "enum": []string{"none", "book"}}, "situation": text, "emergency": boolean, "notes": text, "others": staffArray(text), "contact_id": text, "new_contact": boolean, "attach_matter_id": text, "force_matter": boolean, "format": staffSchema{"type": "string", "enum": []string{"in_person", "video", "telephone"}}, "date": staffSchema{"type": "string", "description": "Firm-zone calendar date, YYYY-MM-DD. Omit date and time for no appointment."}, "time": staffSchema{"type": "string", "description": "Firm-zone clock time, HH:MM."}, "attorney_user_id": text, "method": staffSchema{"type": "string", "enum": []string{"card", "check", "cash", "none", "waived", "pro_bono"}}, "payment_token": staffSchema{"type": "string", "writeOnly": true}, "caller": staffObject(staffSchema{"given_name": text, "family_name": text, "email": text, "phone": text}), "appointment": staffObject(staffSchema{"date": text, "time": text, "format": text, "starts_at": text}), "payment": staffObject(staffSchema{"method": text, "token": staffSchema{"type": "string", "writeOnly": true}})}, "first_name", "last_name", "email", "phone", "practice_area_id")
		request["description"] = "First name, last name, email, phone and practice area are required. Caller fields may be flat or nested under caller. Supply an Idempotency-Key header or idempotency_key field; retain it while recovering the same attempt. A browser form gets a fresh key after a confirmed card decline, rejection, fee change or switch to fees off so staff can correct details or change the payment method. Card requests, including JSON, require quoted_standard_cents or quoted_emergency_cents for the chosen fee type. Read them from /api/payment-methods and send the amount reviewed by the caller. Missing quotes return 400 validation. Changed quotes return 409 consult_fee_changed with amount_cents and enabled before a new intent or charge. Amounts are set by the server. Contact/matter choices follow a 409 guard response."
		request["allOf"] = []any{staffSchema{
			"if":   staffSchema{"anyOf": []any{staffObject(staffSchema{"method": staffSchema{"const": "card"}}, "method"), staffObject(staffSchema{"payment": staffObject(staffSchema{"method": staffSchema{"const": "card"}}, "method")}, "payment")}},
			"then": staffSchema{"if": staffObject(staffSchema{"emergency": staffSchema{"const": true}}, "emergency"), "then": staffSchema{"required": []string{"quoted_emergency_cents"}}, "else": staffSchema{"required": []string{"quoted_standard_cents"}}},
		}}
		params = append(params, staffParameter("Idempotency-Key", "header", "Required unless idempotency_key is supplied in the body.", text))
	case "/api/phone-intake/check":
		request = staffObject(staffSchema{"idempotency_key": text, "first_name": text, "last_name": text, "email": staffSchema{"type": "string", "format": "email"}, "phone": text, "practice_area_id": text, "contact_id": text, "new_contact": boolean, "attach_matter_id": text, "force_matter": boolean}, "first_name", "last_name", "email", "phone", "practice_area_id")
		request["description"] = "The caller's details and the choices made so far, as POST /api/phone-intake takes them. 200 means a save has nothing left to ask. 409 ambiguous_contact lists contacts: send contact_id, or new_contact. 409 existing_matter lists matters: send attach_matter_id, or force_matter. Nothing is saved and no card is taken."
		response = staffObject(staffSchema{"ready": boolean}, "ready")
	case "/api/phone-intake/unfinished":
		response = staffObject(staffSchema{"unfinished": staffArray(unfinished)}, "unfinished")
	case "/api/phone-intake/unfinished/{id}":
		response = unfinished
	case "/api/phone-intake/unfinished/{id}/dismiss":
		request = staffObject(staffSchema{})
		response = staffObject(staffSchema{"id": text, "dismissed": boolean, "message": text}, "id", "dismissed")
	case "/api/phone-intake/unfinished/{id}/card-outcome":
		request = outcomeRequest
		response = staffObject(staffSchema{"id": text, "idempotency_key": text, "outcome": text, "lawpay_transaction_id": text, "amount_cents": integer, "replayed": boolean, "message": text}, "id", "outcome", "amount_cents")
	case "/api/leads/{id}/card-outcome":
		request = outcomeRequest
		response = staffObject(staffSchema{"lead_id": text, "outcome": text, "lawpay_transaction_id": text, "amount_cents": integer, "replayed": boolean, "message": text}, "lead_id", "outcome", "amount_cents")
	case "/api/lead-cards":
		response = staffObject(staffSchema{"lead_cards": staffArray(leadCard)}, "lead_cards")
	case "/api/abandoned-bookings":
		response = staffObject(staffSchema{"abandoned_bookings": staffArray(abandoned)}, "abandoned_bookings")
	case "/api/leads/{id}/finish-booking":
		request = staffObject(staffSchema{"date": staffSchema{"type": "string", "description": "Optional. A new firm-zone date, YYYY-MM-DD, when the client's time has gone. Only for a booking with no calendar event yet. Send with time."}, "time": staffSchema{"type": "string", "description": "Optional. Firm-zone clock time, HH:MM. Send with date."}})
		response = staffObject(staffSchema{"lead_id": text, "matter_id": text, "contact_id": text, "booked": boolean, "replayed": boolean, "paid": boolean, "fee_status": text, "amount_cents": integer, "payment_method": text, "payment_id": text, "video_join_url": text, "video_message": text, "portal_status": text, "portal_reason": text, "portal_mail_status": text, "confirmation_status": text, "confirmation_reason": text, "message": text}, "lead_id", "booked")
	case "/api/leads/{id}/remove-booking":
		request = staffObject(staffSchema{})
		response = staffObject(staffSchema{"lead_id": text, "calendar_event_id": text, "removed": boolean, "replayed": boolean, "message": text}, "lead_id", "removed")
	case "/api/phone-intake/options":
		response = staffObject(staffSchema{"practice_areas": staffArray(staffObject(staffSchema{"id": text, "name": text, "active": boolean}, "id", "name")), "referral_sources": staffArray(text), "situation_length": integer, "default_attorney_user_id": text, "formats": staffArray(text)}, "practice_areas", "referral_sources", "situation_length", "formats")
	case "/api/phone-intake/{id}":
		response = call
	case "/api/phone-intake/{id}/portal-retry", "/api/calls/{id}/portal":
		request = staffObject(staffSchema{})
		response = staffObject(staffSchema{"id": text, "matter_id": text, "portal_status": text, "message": text}, "id", "matter_id", "portal_status")
	case "/api/leads/{id}":
		response = lead
	case "/api/leads/{id}/resolve":
		request = staffObject(staffSchema{})
		response = staffObject(staffSchema{"lead_id": text, "resolved": boolean, "message": text})
	case "/api/home":
		response = staffObject(staffSchema{"leads": staffArray(item), "next_cursor": text, "submitted": staffArray(staffObject(staffSchema{"id": text, "matter_id": text, "matter_name": text, "matter_number": text, "form_title": text, "form_name": text, "client_name": text, "date": text, "submitted_at": staffSchema{"type": "string", "format": "date-time"}, "url": text})), "flags": staffArray(staffObject(staffSchema{"send_id": text, "question_id": text, "message": text, "matter_id": text, "matter_name": text, "matter_number": text, "form_title": text, "form_name": text, "client_name": text, "date": text, "url": text})), "unfinished": staffArray(unfinished), "abandoned_bookings": staffArray(abandoned), "lead_cards": staffArray(leadCard)}, "leads", "next_cursor", "submitted", "flags", "unfinished", "abandoned_bookings", "lead_cards")
		params = append(params, staffParameter("cursor", "query", "Opaque next_cursor from the previous page. Empty starts at the newest intake.", text))
	case "/api/widget/week":
		response = staffObject(staffSchema{"leads": integer, "calls": integer, "total": integer, "since": staffSchema{"type": "string", "format": "date"}}, "leads", "calls", "total", "since")
	case "/api/payment-methods":
		response = staffObject(staffSchema{"card": boolean, "processor_module_id": text, "methods": staffArray(text), "message": text, "card_fees": staffSchema{"type": "object", "additionalProperties": staffSchema{"type": []string{"integer", "null"}}}, "consult_fees": staffObject(staffSchema{"enabled": boolean, "standard_cents": staffSchema{"type": []string{"integer", "null"}}, "emergency_cents": staffSchema{"type": []string{"integer", "null"}}, "currency": text}, "enabled", "standard_cents", "emergency_cents", "currency")}, "card", "methods", "message")
	case "/api/slots":
		response = staffObject(staffSchema{"time_zone": text, "slots": staffArray(staffObject(staffSchema{"date": staffSchema{"type": "string", "format": "date"}, "time": text, "starts_at": staffSchema{"type": "string", "format": "date-time"}, "duration_minutes": integer, "format": text, "formats": staffArray(text), "video_only_day": boolean}, "date", "time", "starts_at", "duration_minutes", "format"))}, "time_zone", "slots")
		params = append(params, staffParameter("format", "query", "Chosen appointment format.", staffSchema{"type": "string", "enum": []string{"in_person", "video", "telephone"}}), staffParameter("emergency", "query", "Use the emergency booking window.", boolean), staffParameter("attorney_user_id", "query", "Video attorney. Omit to use the module default.", text))
	default:
		return
	}
	if len(params) > 0 {
		op["parameters"] = params
	} else {
		delete(op, "parameters")
	}
	responses := map[string]any{"400": staffResponse("Missing quoted amount", errorSchema), "200": staffResponse("Success", response), "401": staffResponse("Sign in through Togavsu", errorSchema), "403": staffResponse("Permission refused", errorSchema), "404": staffResponse("Record unavailable", errorSchema), "409": staffResponse("Duplicate choice or retry required", errorSchema), "422": staffResponse("Correct the request", errorSchema), "502": staffResponse("Core unavailable; retry the same operation", errorSchema)}
	if request != nil {
		op["requestBody"] = staffSchema{"required": rt.Path == "/api/phone-intake", "content": staffSchema{"application/json": staffSchema{"schema": request}, "application/x-www-form-urlencoded": staffSchema{"schema": request}}}
	}
	if rt.Path == "/api/phone-intake" {
		responses["201"] = staffResponse("Call saved", response)
		responses["402"] = staffResponse("Card declined or rejected; no matter written", errorSchema)
	}
	if strings.HasSuffix(rt.Path, "portal-retry") || rt.Path == "/api/calls/{id}/portal" || rt.Path == "/api/leads/{id}/resolve" || rt.Path == "/api/phone-intake" || strings.HasSuffix(rt.Path, "/dismiss") || strings.HasSuffix(rt.Path, "/card-outcome") || strings.HasSuffix(rt.Path, "-booking") {
		responses["303"] = map[string]any{"description": "Browser form saved; follow Location to the result page", "headers": staffSchema{"Location": staffSchema{"schema": text}}}
	}
	op["responses"] = responses
}
