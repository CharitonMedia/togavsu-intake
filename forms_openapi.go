package intake

import "strings"

// questionnaireSchemas supplies the contract for the screens owned by forms.
func questionnaireSchemas(rt route, op map[string]any) {
	if !strings.Contains(rt.Path, "forms") && !strings.Contains(rt.Path, "sends") && !strings.Contains(rt.Path, "questionnaires") && rt.Op != "importQuestionnaireHistory" && rt.Path != "/api/home" && !strings.Contains(rt.Path, "request-details") && !strings.Contains(rt.Path, "/uploads") {
		return
	}
	obj := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer"}
	boolean := map[string]any{"type": "boolean"}
	content := func(schema any) map[string]any {
		return map[string]any{"application/json": map[string]any{"schema": schema}}
	}
	answer := obj(map[string]any{"value": map[string]any{}, "unknown": boolean, "sealed": boolean, "present": boolean, "masked": map[string]any{"type": "string", "description": "An SSN answer with only its last four digits shown. Attorneys, staff and admins only."}})
	answers := map[string]any{"type": "object", "additionalProperties": answer}
	send := obj(map[string]any{"id": str, "matter_id": str, "contact_id": str, "form_name": str, "client_name": str, "matter_name": str, "matter_number": str, "sent_at": str, "state_label": str, "state": map[string]any{"type": "string", "enum": []string{"sent", "submitted", "closed"}}, "version": integer, "form_version_id": str, "answers": answers, "history": map[string]any{"type": "array", "items": obj(map[string]any{"question_id": str, "old": str, "new": str, "editor_user_id": str, "editor_name": str, "editor_role": str, "created_at": str})}, "flags": map[string]any{"type": "array", "items": obj(map[string]any{"question_id": str, "message": str})}, "details_requests": map[string]any{"type": "array", "description": "Details the firm requested on this matter that the client has not answered yet. Shown in the client's questionnaire until they resubmit.", "items": obj(map[string]any{"id": str, "message": str, "requested_at": str})}, "screens": map[string]any{"type": "array", "items": obj(map[string]any{"title": str, "answered": integer, "total": integer})}, "progress": obj(map[string]any{"answered": integer, "total": integer}), "editable": boolean, "submitted_at": str})
	response := any(send)
	if rt.Path == "/api/home" {
		item := obj(map[string]any{"id": str, "send_id": str, "question_id": str, "message": str, "client_name": str, "matter_name": str, "matter_number": str, "matter_id": str, "form_name": str, "date": str})
		response = obj(map[string]any{"leads": map[string]any{"type": "array", "items": obj(map[string]any{})}, "submitted": map[string]any{"type": "array", "items": item}, "flags": map[string]any{"type": "array", "items": item}})
	}
	if rt.Method == "GET" && strings.Contains(rt.Path, "/answers/{question_id}") {
		response = obj(map[string]any{"value": map[string]any{"description": "The answer. For an SSN, the full number for attorneys, staff and admins, and ***-**-**** for a client."}, "unknown": boolean, "sealed": boolean, "masked": map[string]any{"type": "string", "description": "An SSN with only its last four digits shown. Attorneys, staff and admins only."}})
	}
	if rt.Path == "/api/online-forms" {
		area := map[string]any{"type": "string", "description": "A core practice area. Empty means any area without a form of its own."}
		form := map[string]any{"type": "string", "description": "A form that isn't archived. Empty means the general questionnaire Intake comes with."}
		if rt.Method == "GET" {
			response = obj(map[string]any{"data": map[string]any{"type": "array", "items": obj(map[string]any{"practice_area_id": area, "practice_area": str, "form_id": form, "form_name": str})}})
		} else {
			response = obj(map[string]any{"practice_area_id": area, "form_id": form})
		}
	}
	if rt.Path == "/api/online-choices" {
		if rt.Method == "GET" {
			response = obj(map[string]any{"data": map[string]any{"type": "array", "items": obj(map[string]any{"id": str, "practice_area_id": str, "label": str, "about": str, "form_id": str, "form_name": str})}})
		} else {
			response = obj(map[string]any{"practice_area_id": str, "saved": integer})
		}
	}
	if strings.HasSuffix(rt.Path, "/choice") {
		response = obj(map[string]any{"id": str, "form_id": str})
	}
	if rt.Method == "DELETE" {
		response = obj(map[string]any{"deleted": boolean})
	}
	if rt.Method == "GET" && strings.HasSuffix(rt.Path, "/preview") {
		params, _ := op["parameters"].([]map[string]any)
		op["parameters"] = append(params, map[string]any{"name": "audience", "in": "query", "schema": map[string]any{"type": "string", "enum": []string{"staff", "client", "public"}, "default": "staff"}})
	}
	if strings.Contains(rt.Path, "/forms") {
		response = obj(map[string]any{"id": str, "title": str, "slug": str, "version": integer, "version_id": str, "definition": formDefinitionSchema(), "archived": boolean, "created_at": str, "updated_at": str, "previous_version_id": str, "triage_maps": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "array", "items": str}}, "disqualifiers": map[string]any{"type": "array", "items": obj(map[string]any{"field_id": str, "op": str, "value": map[string]any{}, "message": str})}})
	}
	if rt.Method == "GET" && rt.Path == "/api/sends" {
		params, _ := op["parameters"].([]map[string]any)
		op["parameters"] = append(params, map[string]any{"name": "matter_id", "in": "query", "description": "Only this matter. A client token for a matter uses that matter.", "schema": str})
	}
	if rt.Method == "GET" && (rt.Path == "/api/forms" || rt.Path == "/api/sends" || strings.Contains(rt.Path, "/questionnaires")) {
		response = obj(map[string]any{"data": map[string]any{"type": "array", "items": response}, "portal": str})
	}
	if strings.HasSuffix(rt.Path, "/preview") {
		response = obj(map[string]any{"audience": str, "version": integer, "html": str})
	}
	if rt.Method == "POST" {
		request := obj(map[string]any{})
		switch {
		case strings.HasSuffix(rt.Path, "/copy") || strings.HasSuffix(rt.Path, "/archive"):
			request = obj(map[string]any{})
		case strings.Contains(rt.Path, "/forms") && !strings.HasSuffix(rt.Path, "/copy") && !strings.HasSuffix(rt.Path, "/archive"):
			request = obj(map[string]any{"title": str, "definition": formDefinitionSchema(), "triage_maps": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "array", "items": str}}, "disqualifiers": map[string]any{"type": "array", "items": obj(map[string]any{"field_id": str, "op": str, "value": map[string]any{}, "message": str})}, "draft": str, "editor_action": str})
		case rt.Path == "/api/sends" || strings.HasSuffix(rt.Path, "/questionnaires"):
			request = obj(map[string]any{"matter_id": str, "contact_id": str, "form_id": str, "track": str, "idempotency_key": str, "send_again": boolean})
			request["required"] = []string{"contact_id"}
			if rt.Path == "/api/sends" {
				request["required"] = []string{"matter_id", "contact_id"}
			}
			response = obj(map[string]any{"id": str, "version": integer, "form_version_id": str, "message": str, "portal": str, "portal_link": str, "replayed": boolean})
			// Path parameters are added by routes.go; retain the header in that list there.
			params, _ := op["parameters"].([]map[string]any)
			op["parameters"] = append(params, map[string]any{"name": "Idempotency-Key", "in": "header", "required": false, "description": "Use this header or the idempotency_key body field. Reusing the key with the same details returns the original send.", "schema": str})
		case rt.Op == "saveOnlineChoices":
			request = obj(map[string]any{"practice_area_id": str, "choices": map[string]any{"type": "array", "description": "In the order clients read them. An empty list takes them all away.", "items": obj(map[string]any{"label": str, "about": str, "form_id": map[string]any{"type": "string", "description": "A form that isn't archived."}})}})
			request["required"] = []string{"practice_area_id", "choices"}
		case rt.Op == "chooseSendForm":
			request = obj(map[string]any{"choice": map[string]any{"type": "array", "description": "The id of each choice. More than one gives one questionnaire with the questions of all of them.", "items": str}})
			request["required"] = []string{"choice"}
		case rt.Op == "startSendUpload":
			request = obj(map[string]any{"question_id": str, "file_name": str, "size_bytes": integer})
			request["required"] = []string{"question_id", "file_name", "size_bytes"}
			response = obj(map[string]any{"upload_id": str, "part_size_bytes": integer, "next_offset": integer})
		case rt.Op == "sendUploadPart":
			request = map[string]any{"type": "string", "format": "binary", "description": "The file's bytes from offset, at most part_size_bytes of them."}
			response = obj(map[string]any{"next_offset": integer})
			params, _ := op["parameters"].([]map[string]any)
			op["parameters"] = append(params, map[string]any{"name": "offset", "in": "query", "required": true, "description": "Where this part starts: next_offset from the last answer.", "schema": integer})
		case rt.Op == "finishSendUpload":
			request = obj(map[string]any{})
			response = obj(map[string]any{"id": str, "file_id": str, "question_id": str})
		case strings.Contains(rt.Path, "/uploads"):
			request = obj(map[string]any{"question_id": str, "file": map[string]any{"type": "string", "format": "binary"}})
			request["required"] = []string{"file", "question_id"}
			response = obj(map[string]any{"id": str, "file_id": str, "question_id": str})
		case strings.Contains(rt.Path, "/answers/{question_id}"):
			request = answer
		case rt.Op == "importQuestionnaireHistory":
			when := map[string]any{"type": "string", "format": "date-time"}
			item := obj(map[string]any{"source_id": map[string]any{"type": "string", "description": "The old portal's id for this questionnaire. Sending it again adds nothing."}, "matter_id": str, "contact_id": str, "form_id": str, "started_at": when, "updated_at": when, "submitted_at": map[string]any{"type": "string", "format": "date-time", "description": "Leave out for a questionnaire the client hasn't finished."}, "answers": answers})
			item["required"] = []string{"source_id", "matter_id", "contact_id", "form_id", "started_at", "updated_at"}
			request = obj(map[string]any{"questionnaires": map[string]any{"type": "array", "items": item}})
			request["required"] = []string{"questionnaires"}
			response = obj(map[string]any{"data": map[string]any{"type": "array", "items": obj(map[string]any{"source_id": str, "id": str, "added": boolean})}})
		case strings.Contains(rt.Path, "request-details"):
			request = obj(map[string]any{"message": str, "idempotency_key": str})
			response = obj(map[string]any{"requested": boolean, "portal": str, "message": str})
		default:
			request = obj(map[string]any{"answers": answers})
		}
		if strings.Contains(rt.Path, "/forms") && !strings.HasSuffix(rt.Path, "/archive") {
			request["properties"].(map[string]any)["idempotency_key"] = str
			params, _ := op["parameters"].([]map[string]any)
			op["parameters"] = append(params, map[string]any{"name": "Idempotency-Key", "in": "header", "description": "Use this header or the idempotency_key body field. Reusing the key returns the first saved result. Changed details return 409.", "schema": str})
		}
		c := content(request)
		c["application/x-www-form-urlencoded"] = map[string]any{"schema": request}
		if rt.Op == "sendUploadPart" {
			c = map[string]any{"application/octet-stream": map[string]any{"schema": request}}
		} else if rt.Op == "uploadSendFile" {
			c = map[string]any{"multipart/form-data": map[string]any{"schema": request}}
		}
		op["requestBody"] = map[string]any{"required": true, "content": c}
	}
	responses := map[string]any{}
	for _, code := range []string{"200", "201"} {
		responses[code] = map[string]any{"description": "Success", "content": content(response)}
	}
	if rt.Op == "copyForm" || rt.Op == "saveFormVersion" {
		created := map[string]any{"id": str, "version": integer}
		if rt.Op == "saveFormVersion" {
			created["version_id"], created["previous_version_id"] = str, str
		}
		delete(responses, "200")
		responses["201"] = map[string]any{"description": "Created", "content": content(obj(created))}
	}
	if strings.HasSuffix(rt.Path, "/autosave") || strings.HasSuffix(rt.Path, "/answers") {
		responses["204"] = map[string]any{"description": "Answers saved"}
	}
	for _, code := range []string{"401", "403", "404", "409", "413", "422", "502"} {
		responses[code] = map[string]any{"description": "Request could not be completed", "content": content(obj(map[string]any{"code": str, "message": str, "issues": map[string]any{"type": "array", "items": obj(map[string]any{"field": str, "code": str, "message": str})}}))}
	}
	op["responses"] = responses
}

func formDefinitionSchema() map[string]any {
	str := map[string]any{"type": "string"}
	// Recursive definitions use local $defs, so the same schema describes nested
	// repeating questions and all/any conditions without a depth limit.
	ref := func(name string) map[string]any { return map[string]any{"$ref": "#/$defs/" + name} }
	array := func(items any) map[string]any { return map[string]any{"type": "array", "items": items} }
	object := func(p map[string]any) map[string]any { return map[string]any{"type": "object", "properties": p} }
	condition := object(map[string]any{"field": str, "op": str, "value": map[string]any{}, "all": array(ref("condition")), "any": array(ref("condition"))})
	field := object(map[string]any{"id": str, "type": map[string]any{"type": "string", "enum": []string{"text", "email", "tel", "textarea", "number", "date", "select", "multi-select", "boolean", "radio", "address", "masked", "read-only", "hidden", "file", "repeating"}}, "label": str, "help": str, "placeholder": str, "required": map[string]any{"type": "boolean"}, "allow_unknown": map[string]any{"type": "boolean"}, "when": ref("condition"), "options": array(object(map[string]any{"value": str, "label": str})), "fields": array(ref("field")), "audiences": array(str), "min": map[string]any{"type": "number"}, "max": map[string]any{"type": "number"}, "min_date": str, "max_date": str, "pattern": str, "secret_key": str, "value": str})
	sc := object(map[string]any{"id": str, "title": str, "when": ref("condition"), "fields": array(ref("field"))})
	track := object(map[string]any{"id": str, "title": str, "when": ref("condition"), "screens": array(sc)})
	def := object(map[string]any{"id": str, "title": str, "tracks": array(track)})
	def["$id"] = "urn:togavsu:intake:form-definition"
	def["$defs"] = map[string]any{"field": field, "condition": condition}
	return def
}
