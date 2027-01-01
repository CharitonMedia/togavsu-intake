package intake

import (
	"net/http"
	"regexp"
	"strings"
)

// route is one page or JSON endpoint. Every JSON endpoint is listed in the module's
// OpenAPI document at /api/openapi.json, so an agent reaches what a person reaches.
type route struct {
	Method string
	Path   string
	// Op is the operationId in openapi.json; the core names the matching bot tool after it.
	Op      string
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
		{Method: "GET", Path: "/api/leads/{id}", Op: "getLead", Summary: "Read an intake lead and its linked records", h: s.leadAPI},
		{Method: "GET", Path: "/home", Summary: "Intake home: unfinished intakes, leads, submitted questionnaires and flags", Page: true, h: s.homePage},
		{Method: "GET", Path: "/phone-intake", Summary: "Phone intake form", Page: true, h: s.phonePage},
		{Method: "GET", Path: "/phone-intake/{id}", Summary: "One phone intake, with portal retry", Page: true, h: s.phoneDetailPage},
		{Method: "GET", Path: "/widget/week", Summary: "New intake this week", Page: true, h: s.widgetPage},
		{Method: "GET", Path: "/matter/questionnaires", Summary: "Matter questionnaires tab", Page: true, h: s.matterQuestionnairesPage},
		{Method: "GET", Path: "/matter/send", Summary: "Send a questionnaire", Page: true, h: s.sendPage},
		{Method: "GET", Path: "/settings", Summary: "Intake settings and public availability", Page: true, h: s.settingsPage},
		{Method: "GET", Path: "/api/settings/status", Op: "getSettingsStatus", Summary: "Public practice-area availability, current consultation fees and setup explanation", h: s.settingsStatusAPI},
		{Method: "POST", Path: "/api/public-preview", Op: "startPublicPreview", Summary: "Start a preview of the public intake pages, on or off; it charges, books, emails and saves nothing", Kind: audAdmin, h: s.previewAPIStart},
		{Method: "GET", Path: "/forms", Summary: "Form editor", Page: true, h: s.formsPage},
		{Method: "GET", Path: "/forms/{id}", Summary: "Edit one form", Page: true, h: s.formPage},
		{Method: "GET", Path: "/forms/{id}/preview", Summary: "Preview a form", Page: true, h: s.previewPage},
		{Method: "GET", Path: "/forms/new", Summary: "Create an intake form", Kind: audAdmin, Page: true, h: s.newFormPage},
		{Method: "GET", Path: "/matter/answers/{id}", Summary: "Read and edit questionnaire answers", Page: true, h: s.answersPage},
		{Method: "POST", Path: "/api/forms/{id}/copy", Op: "copyForm", Summary: "Copy a form", Kind: audAdmin, h: s.copyFormAPI},
		{Method: "POST", Path: "/api/forms/{id}/archive", Op: "archiveForm", Summary: "Archive a form", Kind: audAdmin, h: s.archiveFormAPI},

		{Method: "GET", Path: "/client/questionnaire", Summary: "Client questionnaire", Kind: audClient, Page: true, h: s.clientQuestionnairePage},

		{Method: "POST", Path: "/api/leads/{id}/resolve", Op: "resolveLead", Summary: "Resolve an intake payment attempt needing staff attention", h: s.resolveApprovalAPI},
		{Method: "GET", Path: "/api/abandoned-bookings", Op: "listAbandonedBookings", Summary: "List public bookings with a saved calendar request, no booking and no recent activity", h: s.abandonedBookingsAPI},
		{Method: "POST", Path: "/api/leads/{id}/finish-booking", Op: "finishLeadBooking", Summary: "Finish an abandoned public booking, or one whose charge an admin confirmed in LawPay, for the client; nothing is made or charged twice", h: s.finishBookingAPI},
		{Method: "GET", Path: "/api/lead-cards", Op: "listLeadCards", Summary: "List public leads whose built-in LawPay card has no final answer, or whose confirmed charge is not booked yet", h: s.leadCardsAPI},
		{Method: "POST", Path: "/api/leads/{id}/card-outcome", Op: "recordLeadCardOutcome", Summary: "Record what LawPay shows for a public lead's card attempt with no final answer: no charge, or the charge and its transaction ID", Kind: audAdmin, h: s.leadCardOutcomeAPI},
		{Method: "POST", Path: "/api/leads/{id}/remove-booking", Op: "removeLeadBooking", Summary: "Remove an abandoned public booking from the calendar; a returning client books a new event", h: s.removeBookingAPI},
		{Method: "GET", Path: "/api/home", Op: "getHome", Summary: "List unfinished intakes, abandoned bookings, lead cards needing a person, leads, submitted questionnaires and flagged answers", h: s.homeAPI},
		{Method: "GET", Path: "/api/widget/week", Op: "getWeekCount", Summary: "Count new intake this week", h: s.widgetAPI},
		{Method: "GET", Path: "/api/payment-methods", Op: "listPaymentMethods", Summary: "Payment methods; card is hidden when no processor is linked", h: s.paymentMethodsAPI},
		{Method: "POST", Path: "/api/phone-intake", Op: "takePhoneIntake", Summary: "Take or retry a phone intake; a retry by another attorney, staff member or admin with the original details takes the unfinished intake over with an audit, for any payment method, unless a card attempt has no final answer", h: s.phoneIntakeAPI},
		{Method: "POST", Path: "/api/phone-intake/check", Op: "checkPhoneIntake", Summary: "Ask what saving a phone intake would ask about the caller and their matter, before taking a card; saves nothing", h: s.phoneCheckAPI},
		{Method: "GET", Path: "/api/phone-intake/unfinished", Op: "listUnfinishedPhoneIntakes", Summary: "List unfinished phone intakes the caller can see, with the saved details to finish each under its key", h: s.unfinishedAPI},
		{Method: "GET", Path: "/api/phone-intake/unfinished/{id}", Op: "getUnfinishedPhoneIntake", Summary: "One unfinished phone intake and its saved details; the card token is never saved", h: s.unfinishedDetailAPI},
		{Method: "POST", Path: "/api/phone-intake/unfinished/{id}/dismiss", Op: "dismissUnfinishedPhoneIntake", Summary: "Dismiss an unfinished phone intake that has no approved or pending card", Kind: audAdmin, h: s.dismissUnfinishedAPI},
		{Method: "POST", Path: "/api/phone-intake/unfinished/{id}/card-outcome", Op: "recordUnfinishedCardOutcome", Summary: "Record what LawPay shows for an unfinished phone intake's card attempt with no final answer: no charge, or the charge and its transaction ID", Kind: audAdmin, h: s.unfinishedCardOutcomeAPI},
		{Method: "GET", Path: "/api/phone-intake/options", Op: "getPhoneIntakeOptions", Summary: "Choices for a phone intake: practice areas, referral sources, situation length and default booking attorney", h: s.phoneOptionsAPI},
		{Method: "GET", Path: "/api/phone-intake/{id}", Op: "getPhoneIntake", Summary: "One phone intake, including conflict hits and portal status", h: s.phoneDetailAPI},
		{Method: "POST", Path: "/api/phone-intake/{id}/portal-retry", Op: "retryPhoneIntakePortal", Summary: "Retry making the client portal account", h: s.retryPortalAPI},
		{Method: "POST", Path: "/api/calls/{id}/portal", Op: "retryCallPortal", Summary: "Retry making the client portal account", h: s.retryPortalAPI},
		{Method: "GET", Path: "/api/slots", Op: "listSlots", Summary: "Consult slots the booking rules and the calendar allow", h: s.slotsAPI},

		{Method: "GET", Path: "/api/matters/{matter_id}/questionnaires", Op: "listMatterQuestionnaires", Summary: "Questionnaires on a matter, with progress, answers and flags", h: s.matterQuestionnairesAPI},
		{Method: "POST", Path: "/api/matters/{matter_id}/questionnaires", Op: "sendMatterQuestionnaire", Summary: "Send a questionnaire to the client", h: s.sendQuestionnaireAPI},
		{Method: "POST", Path: "/api/matters/{matter_id}/request-details", Op: "requestDetails", Summary: "Ask the client for details. The request is saved on the matter and shown in the client's portal questionnaire until the client resubmits.", h: s.requestDetailsAPI},
		{Method: "GET", Path: "/api/sends", Op: "listOpenSends", Summary: "Open questionnaires the caller can see (matter_id); a client sees only their own", Kind: audEither, h: s.openSendsAPI},
		{Method: "POST", Path: "/api/sends", Op: "createSend", Summary: "Send a questionnaire to the client", h: s.sendCreateAPI},
		{Method: "GET", Path: "/api/sends/{id}", Op: "getSend", Summary: "One questionnaire send, answers and edit history", Kind: audEither, h: s.sendAPI},
		{Method: "POST", Path: "/api/sends/{id}/answers", Op: "saveSendAnswers", Summary: "Autosave questionnaire answers", Kind: audEither, h: s.autosaveAPI},
		{Method: "POST", Path: "/api/sends/{id}/autosave", Op: "autosaveSend", Summary: "Autosave questionnaire answers", Kind: audEither, h: s.autosaveAPI},
		{Method: "POST", Path: "/api/sends/{id}/choice", Op: "chooseSendForm", Summary: "Say what help is needed before the questions of an online booking, which picks the questionnaire; nothing changes once a question is answered", Kind: audEither, h: s.chooseSendFormAPI},
		{Method: "POST", Path: "/api/sends/{id}/submit", Op: "submitSend", Summary: "Submit a questionnaire; it stays editable", Kind: audEither, h: s.submitAPI},
		{Method: "GET", Path: "/api/sends/{id}/answers/{question_id}", Op: "getSendAnswer", Summary: "Read one answer; an SSN is shown in full to attorneys, staff and admins and stays masked for clients", Kind: audEither, h: s.answerAPI},
		{Method: "POST", Path: "/api/sends/{id}/answers/{question_id}", Op: "editSendAnswer", Summary: "Edit one answer as staff; the edit is audited", h: s.editAnswerAPI},
		{Method: "POST", Path: "/api/sends/{id}/uploads", Op: "uploadSendFile", Summary: "Upload a file answer onto the matter", Kind: audEither, h: s.uploadAPI},
		{Method: "POST", Path: "/api/sends/{id}/uploads/parts", Op: "startSendUpload", Summary: "Start a file answer sent in parts, for a file of any size the firm takes", Kind: audEither, h: s.startUploadAPI},
		{Method: "POST", Path: "/api/sends/{id}/uploads/parts/{upload_id}", Op: "sendUploadPart", Summary: "Send the next part of a file answer", Kind: audEither, h: s.uploadPartAPI},
		{Method: "POST", Path: "/api/sends/{id}/uploads/parts/{upload_id}/finish", Op: "finishSendUpload", Summary: "Finish a file answer sent in parts and save it on the matter", Kind: audEither, h: s.finishUploadAPI},
		{Method: "DELETE", Path: "/api/sends/{id}/uploads/{upload_id}", Op: "deleteSendUpload", Summary: "Delete an upload the caller created", Kind: audEither, h: s.deleteUploadAPI},
		{Method: "DELETE", Path: "/api/uploads/{id}", Op: "deleteUpload", Summary: "Delete an upload the caller created", Kind: audEither, h: s.deleteUploadAPI},

		{Method: "POST", Path: "/api/questionnaire-history", Op: "importQuestionnaireHistory", Summary: "Bring over questionnaires clients filled in at the portal the firm used before, finished or not. Nobody is told.", Kind: audAdmin, h: s.historyAPI},
		{Method: "GET", Path: "/api/forms", Op: "listForms", Summary: "List intake forms", h: s.formsAPI},
		{Method: "GET", Path: "/api/online-forms", Op: "listOnlineForms", Summary: "The form online visitors answer, by practice area", h: s.onlineFormsAPI},
		{Method: "POST", Path: "/api/online-forms", Op: "saveOnlineForm", Summary: "Pick the form online visitors answer for one practice area, or for any other area", Kind: audAdmin, h: s.saveOnlineFormAPI},
		{Method: "GET", Path: "/api/client-words", Op: "listClientWords", Summary: "The words clients read on the online pages and in the confirmation email", h: s.clientWordsAPI},
		{Method: "POST", Path: "/api/client-words", Op: "saveClientWords", Summary: "Change words clients read. Texts left out stay as they are, and an empty one goes back to Intake's", Kind: audAdmin, h: s.saveClientWordsAPI},
		{Method: "GET", Path: "/api/online-choices", Op: "listOnlineChoices", Summary: "What online visitors can pick before the questions, by practice area, and the form each leads to", h: s.onlineChoicesAPI},
		{Method: "POST", Path: "/api/online-choices", Op: "saveOnlineChoices", Summary: "Replace what online visitors can pick before the questions for one practice area", Kind: audAdmin, h: s.saveOnlineChoicesAPI},
		{Method: "GET", Path: "/api/client-areas", Op: "listClientAreas", Summary: "Practice areas the way clients choose them online", h: s.clientAreasAPI},
		{Method: "POST", Path: "/api/client-areas", Op: "saveClientArea", Summary: "Change how clients read one practice area online, where it stands, or whether it is offered", Kind: audAdmin, h: s.saveClientAreaAPI},
		{Method: "GET", Path: "/api/review-areas", Op: "listReviewAreas", Summary: "Practice areas, and which of them have their cases read before a visitor picks a time", h: s.reviewAreasAPI},
		{Method: "POST", Path: "/api/review-areas", Op: "saveReviewArea", Summary: "Read cases first for one practice area, or stop when form_id is empty", Kind: audAdmin, h: s.saveReviewAreaAPI},
		{Method: "GET", Path: "/review", Summary: "One case waiting for the firm to read", Page: true, h: s.reviewPage},
		{Method: "GET", Path: "/api/case-reviews", Op: "listCaseReviews", Summary: "List cases waiting for the firm to read, the closest deadline first and then the longest wait", h: s.reviewsAPI},
		{Method: "GET", Path: "/api/case-reviews/{id}", Op: "getCaseReview", Summary: "One case: who sent it, their answers, and where it stands", h: s.reviewAPI},
		{Method: "POST", Path: "/api/case-reviews/{id}/accept", Op: "acceptCaseReview", Summary: "Accept a case: open its matter, run the conflict check and email the person a link to pick a free consultation time; on an accepted case, send a new link", h: s.acceptReviewAPI},
		{Method: "POST", Path: "/api/case-reviews/{id}/decline", Op: "declineCaseReview", Summary: "Decline a case, delete its sealed answers and, when asked, email the person the firm's words; on a declined case whose email did not go, try it again", h: s.declineReviewAPI},
		{Method: "GET", Path: "/api/same-day-requests", Op: "listSameDayRequests", Summary: "List people who asked to meet today and wait for an answer, the longest wait first", h: s.sameDayAPI},
		{Method: "POST", Path: "/api/same-day-requests/{id}/approve", Op: "approveSameDayRequest", Summary: "Approve a same-day visit: open the person's matter and email them a link to pick a time today and pay; sent again, it sends a new link", h: s.approveSameDayAPI},
		{Method: "POST", Path: "/api/same-day-requests/{id}/decline", Op: "declineSameDayRequest", Summary: "Decline a same-day visit; nothing is sent, and the person can still book another day", h: s.declineSameDayAPI},
		{Method: "POST", Path: "/api/forms", Op: "createForm", Summary: "Create a form", Kind: audAdmin, h: s.createFormAPI},
		{Method: "GET", Path: "/api/forms/{id}", Op: "getForm", Summary: "Get a form and its current version", h: s.formAPI},
		{Method: "POST", Path: "/api/forms/{id}", Op: "saveForm", Summary: "Save a new form version; older answers keep their version", Kind: audAdmin, h: s.saveFormAPI},
		{Method: "POST", Path: "/api/forms/{id}/versions", Op: "saveFormVersion", Summary: "Save a new form version; older answers keep their version", Kind: audAdmin, h: s.saveFormAPI},
		{Method: "GET", Path: "/api/forms/{id}/preview", Op: "previewForm", Summary: "Preview a form as staff, client or public", h: s.previewAPI},

		{Method: "GET", Path: "/start", Summary: "Public intake orientation", Public: true, public: s.publicStart},
		{Method: "GET", Path: "/triage", Summary: "Public intake triage", Public: true, public: s.publicTriage},
		{Method: "GET", Path: "/booking", Summary: "Public intake booking", Public: true, public: s.publicBooking},
		{Method: "GET", Path: "/payment", Summary: "Public intake payment", Public: true, public: s.publicPayment},
		{Method: "GET", Path: "/questionnaire", Summary: "Public intake questionnaire", Public: true, public: s.publicQuestionnaire},
		{Method: "GET", Path: "/case", Summary: "Public intake: the visitor's case, for the firm to read before it sets a time", Public: true, public: s.publicReview},
		{Method: "POST", Path: "/api/public/case", Op: "publicSendCase", Summary: "Send the case for the firm to read", Public: true, public: s.publicReviewSubmit},
		{Method: "POST", Path: "/api/public/case/answers", Op: "publicSaveCase", Summary: "Keep the case's answers so far and check one section of them", Public: true, public: s.publicReviewSave},
		{Method: "GET", Path: "/schedule", Summary: "Public intake: open the link sent when the firm accepts a case", Public: true, public: s.publicSchedule},
		{Method: "GET", Path: "/help", Summary: "Public intake: other places to turn, for someone whose case the firm declined", Public: true, public: s.publicHelp},
		{Method: "POST", Path: "/api/public/schedule", Op: "publicOpenScheduleLink", Summary: "Go on to pick a time with the code from an acceptance link", Public: true, public: s.publicScheduleStart},
		{Method: "POST", Path: "/api/public/questionnaire", Op: "publicSubmitQuestionnaire", Summary: "Submit the booked intake questionnaire", Public: true, public: s.publicQuestionnaireSubmit},
		{Method: "POST", Path: "/api/public/questionnaire/answers", Op: "publicSaveQuestionnaire", Summary: "Keep the answers so far and check one section of the booked intake questionnaire", Public: true, public: s.publicQuestionnaireSave},
		{Method: "POST", Path: "/api/public/questionnaire/choice", Op: "publicChooseQuestionnaire", Summary: "Say what help is needed before the questions, which picks the booked intake questionnaire", Public: true, public: s.publicChooseForm},
		{Method: "POST", Path: "/api/public/step", Op: "publicNextStep", Summary: "Issue the next public step token", Public: true, public: s.publicStep},
		{Method: "POST", Path: "/api/public/lead", Op: "publicCreateLead", Summary: "Record the public lead before payment", Public: true, public: s.publicLead},
		{Method: "POST", Path: "/api/public/book", Op: "publicBookSlot", Summary: "Hold a consult slot on the public flow", Public: true, public: s.publicBook},
		{Method: "POST", Path: "/api/public/pay", Op: "publicPay", Summary: "Pay the server-set consult amount", Public: true, public: s.publicPay},
		{Method: "GET", Path: "/today", Summary: "Where the link in a same-day approval lands", Public: true, public: s.publicToday},
		{Method: "POST", Path: "/api/public/today", Op: "publicOpenToday", Summary: "Open today for the person the firm approved, with the code from their email", Public: true, public: s.publicScheduleStart},
		{Method: "POST", Path: "/api/public/same-day", Op: "publicAskForToday", Summary: "Ask the firm for a visit today. Nothing is booked or charged", Public: true, public: s.sameDayRequest},
		{Method: "GET", Path: "/api/public/slots", Op: "publicListSlots", Summary: "Public consult slots", Public: true, public: s.publicSlots},
	}
	rs = append(rs, s.layoutRoutes()...)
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
	writeJSON(w, http.StatusOK, s.openapiDoc())
}

// openapiDoc lists every JSON endpoint in Server.routes. Paths are relative to the
// server url /m/intake, so each operation appears once with its own operationId.
func (s *Server) openapiDoc() map[string]any {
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
		layoutOperation(rt, op)
		publicOperation(rt, op)
		op["operationId"] = rt.Op
		paths[p][strings.ToLower(rt.Method)] = op
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]string{"title": "Togavsu Intake", "version": Version,
			"description": "Agent API of the Intake module, served by the core under " + Prefix + "/api/. Staff and client calls carry the viewer's " + contextHeader + " header, and the module acts only as that viewer can. Public calls carry step_token instead."},
		"servers": []map[string]string{{"url": Prefix}},
		"components": map[string]any{"securitySchemes": map[string]any{"context": map[string]string{
			"type": "apiKey", "in": "header", "name": contextHeader}}},
		"security": []map[string][]string{{"context": {}}},
		"paths":    paths,
	}
}
