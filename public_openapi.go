package intake

import "strings"

func publicOperation(rt route, op map[string]any) {
	if !rt.Public || !strings.HasPrefix(rt.Path, "/api/") {
		return
	}
	text, boolean, integer := staffString(), staffBool(), staffInt()
	props := staffSchema{"step_token": text, "csrf": text, "lead_id": text, "module_csrf": text, "_return": text}
	response := staffObject(staffSchema{"lead_id": text, "step_token": text, "csrf": text})
	switch rt.Path {
	case "/api/public/lead":
		for _, k := range []string{"first_name", "last_name", "email", "phone", "situation", "track", "practice_area_id", "street_address", "city", "region", "postal_code", "referral_source", "referral_other", "other_party_name", "other_party_address", "article"} {
			props[k] = text
		}
		props["other_party_date_of_birth"] = staffSchema{"type": "string", "format": "date", "description": "Date of birth for the first named person in others, for family law when known. Kept on the lead and sent to that person's core conflict record."}
		props["date_of_birth"] = staffSchema{"type": "string", "format": "date", "description": "The visitor's own date of birth, if they gave it. It goes on a new contact and on their conflict record."}
		props["other_party_name"] = staffSchema{"type": "string", "description": "The other party. Required when the practice area asks for one, and counted as the first person in others."}
		props["lead_id"] = staffSchema{"type": "string", "description": "The lead this visit already recorded, to correct its details before paying. Without it, a new lead is recorded."}
		props["practice_area_id"] = staffSchema{"type": "string", "description": "An active core practice-area id selected from the public form. Inactive and unavailable areas are refused before saving the lead, and so is a missing one, unless the firm named a practice area for people who don't pick."}
		props["emergency"], props["consent"], props["others"] = boolean, boolean, staffArray(text)
		response["properties"].(staffSchema)["recorded_before_payment"] = boolean
		response["properties"].(staffSchema)["next"] = staffSchema{"type": "string", "enum": []string{"booking", "case"}, "description": "case when the firm reads this kind of case before it sets a time."}
	case "/api/public/book":
		response["properties"].(staffSchema)["pay_url"] = staffSchema{"type": "string", "description": "Where the client reviews the visit and pays. It opens this one booking, so give it only to them. It lasts as long as the step token."}
		for _, k := range []string{"date", "time", "starts_at", "format", "attorney_user_id", "track", "practice_area_id"} {
			props[k] = text
		}
		props["emergency"] = boolean
	case "/api/public/pay":
		props["method"], props["payment_token"], props["amount_cents"] = text, staffSchema{"type": "string", "writeOnly": true}, integer
		response = staffObject(staffSchema{"lead_id": text, "matter_id": text, "contact_id": text, "paid": boolean, "fee_status": text, "amount_cents": integer, "payment_method": text, "payment_id": text, "portal_status": text, "portal_reason": text, "portal_mail_status": text, "choose_password_path": staffSchema{"type": "string", "description": "For a new client: a one-use path on the firm's site where they choose their portal password and go on to their questionnaire. Give it to no one else."}, "portal_path": staffSchema{"type": "string", "description": "For a client who already signs in to the portal: their questionnaire there."}, "confirmation_status": text, "confirmation_reason": text, "replayed": boolean})
	case "/api/public/same-day":
		response = staffObject(staffSchema{"lead_id": text, "state": text, "message": staffSchema{"type": "string", "description": "What to tell the visitor. The firm answers by email or phone."}})
	case "/api/public/schedule", "/api/public/today":
		props["code"] = staffSchema{"type": "string", "description": "The code in the link the firm emailed."}
		response["properties"].(staffSchema)["next"] = staffSchema{"type": "string", "enum": []string{"booking", "questionnaire"}}
	case "/api/public/questionnaire", "/api/public/case":
		props["answers"] = staffSchema{"type": "object", "additionalProperties": staffObject(staffSchema{"value": staffSchema{}, "unknown": boolean})}
		response = staffObject(staffSchema{"lead_id": text, "state": text})
	case "/api/public/questionnaire/answers", "/api/public/case/answers":
		props["answers"] = staffSchema{"type": "object", "additionalProperties": staffObject(staffSchema{"value": staffSchema{}, "unknown": boolean})}
		props["screen"] = staffSchema{"type": "string", "description": "The section to check, by its id. A required question it holds without an answer comes back as an issue. Every answer sent is kept either way."}
		response = staffObject(staffSchema{"lead_id": text, "state": text, "step_token": text, "csrf": text})
	case "/api/public/questionnaire/choice":
		props["choice"] = staffArray(staffSchema{"type": "string", "description": "A choice's id. More than one gives one questionnaire with the questions of all of them."})
		response = staffObject(staffSchema{"lead_id": text, "form_id": text})
	case "/api/public/slots":
		response = staffObject(staffSchema{"slots": staffArray(staffObject(staffSchema{"starts_at": text, "date": text, "time": text, "format": text, "duration_minutes": integer})), "time_zone": text, "ask_for_today": staffSchema{"type": "boolean", "description": "Today has an open time, and the firm approves same-day visits itself. Ask for one with POST /api/public/same-day, or call the firm."}})
	}
	if rt.Method == "POST" {
		required := []string{"step_token", "csrf"}
		op["requestBody"] = staffSchema{"required": true, "content": staffSchema{"application/json": staffSchema{"schema": publicRequestSchema(rt.Path, props, required)}, "application/x-www-form-urlencoded": staffSchema{"schema": publicRequestSchema(rt.Path, props, required)}}}
	}
	op["responses"] = staffSchema{"400": staffResponse("Card requests require amount_cents with the amount the caller reviewed", staffObject(staffSchema{"code": text, "message": text})), "200": staffResponse("Success", response), "201": staffResponse("Created", response), "303": staffSchema{"description": "Follow Location to the next public page"}, "409": staffResponse("Review the current consultation fee before a new charge", staffObject(staffSchema{"code": text, "message": text, "amount_cents": staffSchema{"type": []string{"integer", "null"}}, "enabled": boolean})), "422": staffResponse("Correct the request", staffObject(staffSchema{"code": text, "message": text}))}
}

func publicRequestSchema(path string, props staffSchema, required []string) staffSchema {
	schema := staffObject(props, required...)
	if path == "/api/public/pay" {
		schema["description"] = "For every card request, send amount_cents from the payment page. Missing amounts return 400 validation; a changed amount returns 409 consult_fee_changed with current amount_cents and enabled before a new intent or charge. No amount is needed for a fee-due or fees-off booking."
		schema["allOf"] = []any{staffSchema{"if": staffObject(staffSchema{"method": staffSchema{"const": "card"}}, "method"), "then": staffSchema{"required": []string{"amount_cents"}}}}
	}
	return schema
}
