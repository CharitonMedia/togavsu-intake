package intake

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// route is one page or JSON endpoint. Every JSON endpoint is listed in the module's
// OpenAPI document at /api/openapi.json, so an agent reaches what a person reaches.
type route struct {
	Method  string
	Path    string
	Summary string
	Kind    audience
	Page    bool
	Public  bool
	h       func(http.ResponseWriter, *http.Request, viewer)
	public  func(http.ResponseWriter, *http.Request)
	handler http.HandlerFunc
}

func (s *Server) routes() []route {
	rs := []route{
		{Method: "GET", Path: "/lead", Summary: "Open an intake lead", Page: true, h: s.leadPage},
		{Method: "GET", Path: "/api/leads/{id}", Summary: "Read an intake lead and its linked records", h: s.leadAPI},
		{Method: "GET", Path: "/home", Summary: "Intake home: leads, submitted questionnaires and flags", Page: true, h: s.homePage},
		{Method: "GET", Path: "/phone-intake", Summary: "Phone intake form", Page: true, h: s.phonePage},
		{Method: "GET", Path: "/phone-intake/{id}", Summary: "One phone intake, with portal retry", Page: true, h: s.phoneDetailPage},
		{Method: "GET", Path: "/widget/week", Summary: "New intake this week", Page: true, h: s.widgetPage},
		{Method: "GET", Path: "/matter/questionnaires", Summary: "Matter questionnaires tab", Page: true, h: s.matterQuestionnairesPage},
		{Method: "GET", Path: "/matter/send", Summary: "Send a questionnaire", Page: true, h: s.sendPage},
		{Method: "GET", Path: "/settings", Summary: "Intake settings and public availability", Page: true, h: s.settingsPage},
		{Method: "GET", Path: "/api/settings/status", Summary: "Public practice-area availability, current consultation fees and setup explanation", h: s.settingsStatusAPI},
		{Method: "GET", Path: "/forms", Summary: "Form editor", Page: true, h: s.formsPage},
		{Method: "GET", Path: "/forms/{id}", Summary: "Edit one form", Page: true, h: s.formPage},
		{Method: "GET", Path: "/forms/{id}/preview", Summary: "Preview a form", Page: true, h: s.previewPage},
		{Method: "GET", Path: "/forms/new", Summary: "Create an intake form", Kind: audAdmin, Page: true, h: s.newFormPage},
		{Method: "GET", Path: "/matter/answers/{id}", Summary: "Read and edit questionnaire answers", Page: true, h: s.answersPage},
		{Method: "POST", Path: "/api/forms/{id}/copy", Summary: "Copy a form", Kind: audAdmin, h: s.copyFormAPI},
		{Method: "POST", Path: "/api/forms/{id}/archive", Summary: "Archive a form", Kind: audAdmin, h: s.archiveFormAPI},

		{Method: "GET", Path: "/client/questionnaire", Summary: "Client questionnaire", Kind: audClient, Page: true, h: s.clientQuestionnairePage},

		{Method: "POST", Path: "/api/leads/{id}/resolve", Summary: "Resolve an intake payment attempt needing staff attention", h: s.resolveApprovalAPI},
		{Method: "GET", Path: "/api/home", Summary: "List leads, submitted questionnaires and flagged answers", h: s.homeAPI},
		{Method: "GET", Path: "/api/widget/week", Summary: "Count new intake this week", h: s.widgetAPI},
		{Method: "GET", Path: "/api/payment-methods", Summary: "Payment methods; card is hidden when no processor is linked", h: s.paymentMethodsAPI},
		{Method: "POST", Path: "/api/phone-intake", Summary: "Take or retry a phone intake; admin retries with original details adopt approved workflows with an audit", h: s.phoneIntakeAPI},
		{Method: "GET", Path: "/api/phone-intake/{id}", Summary: "One phone intake, including conflict hits and portal status", h: s.phoneDetailAPI},
		{Method: "POST", Path: "/api/phone-intake/{id}/portal-retry", Summary: "Retry making the client portal account", h: s.retryPortalAPI},
		{Method: "POST", Path: "/api/calls/{id}/portal", Summary: "Retry making the client portal account", h: s.retryPortalAPI},
		{Method: "GET", Path: "/api/slots", Summary: "Consult slots the booking rules and the calendar allow", h: s.slotsAPI},

		{Method: "GET", Path: "/api/matters/{matter_id}/questionnaires", Summary: "Questionnaires on a matter, with progress, answers and flags", h: s.matterQuestionnairesAPI},
		{Method: "POST", Path: "/api/matters/{matter_id}/questionnaires", Summary: "Send a questionnaire to the client", h: s.sendQuestionnaireAPI},
		{Method: "POST", Path: "/api/matters/{matter_id}/request-details", Summary: "Ask the client for details", h: s.requestDetailsAPI},
		{Method: "POST", Path: "/api/sends", Summary: "Send a questionnaire to the client", h: s.sendCreateAPI},
		{Method: "GET", Path: "/api/sends/{id}", Summary: "One questionnaire send, answers and edit history", Kind: audEither, h: s.sendAPI},
		{Method: "POST", Path: "/api/sends/{id}/answers", Summary: "Autosave questionnaire answers", Kind: audEither, h: s.autosaveAPI},
		{Method: "POST", Path: "/api/sends/{id}/autosave", Summary: "Autosave questionnaire answers", Kind: audEither, h: s.autosaveAPI},
		{Method: "POST", Path: "/api/sends/{id}/submit", Summary: "Submit a questionnaire; it stays editable", Kind: audEither, h: s.submitAPI},
		{Method: "GET", Path: "/api/sends/{id}/answers/{question_id}", Summary: "Read one answer; sensitive values stay masked", Kind: audEither, h: s.answerAPI},
		{Method: "POST", Path: "/api/sends/{id}/answers/{question_id}", Summary: "Edit one answer as staff; the edit is audited", h: s.editAnswerAPI},
		{Method: "POST", Path: "/api/sends/{id}/uploads", Summary: "Upload a file answer onto the matter", Kind: audEither, h: s.uploadAPI},
		{Method: "DELETE", Path: "/api/sends/{id}/uploads/{upload_id}", Summary: "Delete an upload the caller created", Kind: audEither, h: s.deleteUploadAPI},
		{Method: "DELETE", Path: "/api/uploads/{id}", Summary: "Delete an upload the caller created", Kind: audEither, h: s.deleteUploadAPI},

		{Method: "GET", Path: "/api/forms", Summary: "List intake forms", h: s.formsAPI},
		{Method: "POST", Path: "/api/forms", Summary: "Create a form", Kind: audAdmin, h: s.createFormAPI},
		{Method: "GET", Path: "/api/forms/{id}", Summary: "Get a form and its current version", h: s.formAPI},
		{Method: "POST", Path: "/api/forms/{id}", Summary: "Save a new form version; older answers keep their version", Kind: audAdmin, h: s.saveFormAPI},
		{Method: "POST", Path: "/api/forms/{id}/versions", Summary: "Save a new form version; older answers keep their version", Kind: audAdmin, h: s.saveFormAPI},
		{Method: "GET", Path: "/api/forms/{id}/preview", Summary: "Preview a form as staff, client or public", h: s.previewAPI},

		{Method: "GET", Path: "/start", Summary: "Public intake orientation", Public: true, public: s.publicStart},
		{Method: "GET", Path: "/triage", Summary: "Public intake triage", Public: true, public: s.publicTriage},
		{Method: "GET", Path: "/booking", Summary: "Public intake booking", Public: true, public: s.publicBooking},
		{Method: "GET", Path: "/payment", Summary: "Public intake payment", Public: true, public: s.publicPayment},
		{Method: "GET", Path: "/questionnaire", Summary: "Public intake questionnaire", Public: true, public: s.publicQuestionnaire},
		{Method: "POST", Path: "/api/public/questionnaire", Summary: "Submit the booked intake questionnaire", Public: true, public: s.publicQuestionnaireSubmit},
		{Method: "POST", Path: "/api/public/step", Summary: "Issue the next public step token", Public: true, public: s.publicStep},
		{Method: "POST", Path: "/api/public/lead", Summary: "Record the public lead before payment", Public: true, public: s.publicLead},
		{Method: "POST", Path: "/api/public/book", Summary: "Hold a consult slot on the public flow", Public: true, public: s.publicBook},
		{Method: "POST", Path: "/api/public/pay", Summary: "Pay the server-set consult amount", Public: true, public: s.publicPay},
		{Method: "GET", Path: "/api/public/slots", Summary: "Public consult slots", Public: true, public: s.publicSlots},
	}
	for i := range rs {
		if rs[i].Public {
			rs[i].handler = rs[i].public
			continue
		}
		rs[i].handler = s.guard(rs[i].Kind, rs[i].h)
	}
	rs = append(rs,
		route{Method: "GET", Path: "/api/openapi.json", Summary: "This document", handler: s.openapi},
		route{Method: "GET", Path: "/api/{$}", Summary: "API index", handler: s.openapi},
	)
	return rs
}

var pathParam = regexp.MustCompile(`\{([a-z_]+)\}`)

func (s *Server) openapi(w http.ResponseWriter, r *http.Request) {
	paths := map[string]map[string]any{}
	for _, rt := range s.routes() {
		if rt.Page || !strings.HasPrefix(rt.Path, "/api/") || rt.Path == "/api/{$}" || rt.Path == "/api/openapi.json" {
			continue
		}
		p := rt.Path
		if paths[p] == nil {
			paths[p] = map[string]any{}
		}
		var params []map[string]any
		for _, m := range pathParam.FindAllStringSubmatch(rt.Path, -one) {
			params = append(params, map[string]any{"name": m[one], "in": "path", "required": true, "schema": map[string]string{"type": "string"}})
		}
		op := map[string]any{"summary": rt.Summary, "responses": map[string]any{"200": map[string]string{"description": "JSON"}}}
		if params != nil {
			op["parameters"] = params
		}
		questionnaireSchemas(rt, op)
		switch rt.Kind {
		case audAdmin:
			op["x-roles"] = []string{"admin"}
		case audClient, audEither:
			op["x-roles"] = []string{"admin", "attorney", "staff", "client"}
		default:
			if rt.Public {
				op["x-roles"] = []string{"public"}
			} else {
				op["x-roles"] = []string{"admin", "attorney", "staff"}
			}
		}
		staffOperation(rt, op, params)
		publicOperation(rt, op)
		paths[p][strings.ToLower(rt.Method)] = op
		// Agents and the help guide also look up paths under /m/intake/.
		framed := "/m/" + ID + p
		if paths[framed] == nil {
			paths[framed] = map[string]any{}
		}
		paths[framed][strings.ToLower(rt.Method)] = op
	}
	keys := make([]string, zero, len(paths))
	for k := range paths {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := map[string]any{}
	for _, k := range keys {
		ordered[k] = paths[k]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]string{"title": "Togavsu Intake", "version": Version},
		"components": map[string]any{"securitySchemes": map[string]any{"context": map[string]string{
			"type": "apiKey", "in": "header", "name": contextHeader}}},
		"security": []map[string][]string{{"context": {}}},
		"paths":    ordered,
	})
}
