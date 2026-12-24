package acceptance

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

const (
	documentsLine   = "Have documents for us? Bring them to your consultation, or call the firm to ask how to send them."
	documentsPicker = `data-field-file="papers"`
	submitButton    = "Submit questionnaire"
	notInThisForm   = "Choose a question from this questionnaire."
)

var samplePDF = []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n")

// documentsDefinition is the general questionnaire with a required document question,
// a document question inside a repeating group, a repeating group that holds only a
// document question, and a screen that holds only a document question. One rule sits
// on the document question and one on another question.
func documentsDefinition() map[string]any {
	field := func(id, typ, label string, required bool) map[string]any {
		f := map[string]any{"id": id, "type": typ, "label": label}
		if required {
			f["required"] = true
		}
		return f
	}
	group := func(id, label string, fields ...any) map[string]any {
		return map[string]any{"id": id, "type": "repeating", "label": label, "fields": fields}
	}
	return map[string]any{
		"title": "General firm intake",
		"definition": map[string]any{
			"tracks": []any{map[string]any{
				"id": "general", "title": "General",
				"screens": []any{
					map[string]any{"id": "about_you", "title": "About you", "fields": []any{
						field("first_name", "text", "First name", true),
						field("last_name", "text", "Last name", true),
						field("email", "email", "Email", true),
						field("phone", "tel", "Phone", true),
					}},
					map[string]any{"id": "other_people", "title": "Other people involved", "fields": []any{
						group("others", "Anyone else involved",
							field("name", "text", "Name", false),
							field("proof", "file", "A paper that names them", false)),
					}},
					map[string]any{"id": "what_happened", "title": "What happened", "fields": []any{
						field("situation", "textarea", "What happened, in your own words", true),
						field("referral", "text", "How did you hear about us?", false),
						group("receipts", "Receipts you kept",
							field("receipt", "file", "A receipt", false)),
					}},
					map[string]any{"id": "documents", "title": "Papers for the lawyer", "fields": []any{
						field("papers", "file", "A document you want us to see", true),
					}},
					map[string]any{"id": "consent", "title": "Consent", "fields": []any{
						field("consent", "boolean", "I agree you may use these answers", true),
					}},
				},
			}},
		},
		"disqualifiers": []any{
			map[string]any{"field_id": "papers", "op": "notExists", "value": nil, "message": "No document was given."},
			map[string]any{"field_id": "referral", "op": "eq", "value": "another lawyer", "message": "Referred by another lawyer."},
		},
	}
}

// documentsVisitor takes a website visitor as far as the questionnaire.
func documentsVisitor(k *kit, tag string) (*pub, string) {
	k.t.Helper()
	p := k.public("SyntheticDocuments/2026")
	p.start()
	lead := k.str(k.wantOne(p.lead(k.email(tag), k.phone(), "Avery", "Sample"), http.StatusOK, http.StatusCreated), "lead_id")
	k.publicBook(p, lead)
	k.wantOne(p.do(http.MethodPost, "/p/intake/api/public/pay", map[string]any{
		"step_token": p.tok, "lead_id": lead, "amount_cents": feeCents,
	}), http.StatusOK, http.StatusCreated)
	return p, lead
}

func documentsPage(k *kit, p *pub, lead string) coretest.Resp {
	k.t.Helper()
	return k.want(p.browser("GET", "/p/intake/questionnaire?lead="+lead+"&step_token="+p.tok, nil), http.StatusOK)
}

func documentAnswers(k *kit, send string) int {
	k.t.Helper()
	return k.moduleCount(`SELECT count(*) FROM answers WHERE send_id=$1 AND question_id IN ('papers','proof','receipt','receipts')`, send)
}

func sendState(k *kit, send string) string {
	k.t.Helper()
	return k.moduleString(`SELECT state FROM form_sends WHERE id=$1`, send)
}

func flags(k *kit, send, message string) int {
	k.t.Helper()
	return k.moduleCount(`SELECT count(*) FROM answer_edits e JOIN answers a ON a.id=e.answer_id WHERE a.send_id=$1 AND e.editor_role='flag' AND e.new_value_json=$2`, send, message)
}

// The seed questionnaire asks for a document. A website visitor gets no file picker
// and is told what to do with documents, on the questionnaire and after submitting.
// A signed-in client and staff still get the picker for the same form.
func TestPublicQuestionnaireLeavesOutDocuments(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	p, lead := documentsVisitor(k, "seed")
	page := documentsPage(k, p, lead)
	for _, gone := range []string{`type="file"`, "data-field-file", "A document you want us to see", "Documents you have"} {
		if strings.Contains(page.Body, gone) {
			t.Fatalf("the public questionnaire still shows %q: %s", gone, page.Body)
		}
	}
	line, button := strings.Index(page.Body, documentsLine), strings.Index(page.Body, submitButton)
	if line < 0 || button < 0 || line > button {
		t.Fatalf("the documents line is not above the Submit button: %s", page.Body)
	}
	f := publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
	fillQuestionnaireP2(t, &f)
	done := k.want(p.browser("POST", "", &f), http.StatusOK)
	if !strings.Contains(done.Body, "Your answers have been submitted.") || !strings.Contains(done.Body, documentsLine) {
		t.Fatalf("the submitted page: %s", done.Body)
	}
	if sendState(k, lead) != "submitted" || documentAnswers(k, lead) != 0 {
		t.Fatalf("state %s, document answers %d", sendState(k, lead), documentAnswers(k, lead))
	}
	// Staff are told nothing false: the document question is there, unanswered.
	matter := k.moduleString(`SELECT matter_id FROM form_sends WHERE id=$1`, lead)
	staff := browserGet(t, k, coretest.Staff, "/matter/answers/"+lead, matter)
	if !strings.Contains(staff, "A document you want us to see") || strings.Contains(staff, "Uploaded document") {
		t.Fatalf("the staff view of the public questionnaire: %s", staff)
	}

	send := k.sendForm("", k.Open, k.ClientContact)
	client := browserGet(t, k, coretest.ClientRole, "/client/questionnaire?send_id="+send, "")
	if !strings.Contains(client, documentsPicker) || strings.Contains(client, documentsLine) {
		t.Fatalf("the signed-in client lost the file picker: %s", client)
	}
	staff = browserGet(t, k, coretest.Staff, "/matter/answers/"+send, k.Open)
	if !strings.Contains(staff, documentsPicker) {
		t.Fatalf("staff lost the file picker: %s", staff)
	}
}

// A required document question, one inside a repeating group, a repeating group and a
// screen that hold nothing else: the visitor sees no empty screen and can submit. A
// file id posted for the document question saves nothing. The rule on the document
// question doesn't stop the submission; the rule on another question still flags.
func TestPublicQuestionnaireWithRequiredDocument(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	// The first visit writes the seed form; the firm then edits it.
	first, firstLead := documentsVisitor(k, "before")
	documentsPage(k, first, firstLead)
	k.want(k.do(coretest.Admin, "POST", "/api/forms/general-intake", "", documentsDefinition()), http.StatusCreated)

	// A signed-in client still has to give the required document.
	send := k.sendForm("", k.Open, k.ClientContact)
	typed := map[string]any{
		"first_name": map[string]any{"value": "Avery"},
		"last_name":  map[string]any{"value": "Sample"},
		"email":      map[string]any{"value": "avery.sample@example.test"},
		"phone":      map[string]any{"value": "+15555550100"},
		"situation":  map[string]any{"value": "A sample contract dispute in 2026."},
		"consent":    map[string]any{"value": true},
	}
	k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/autosave", k.Open, map[string]any{"answers": typed}), http.StatusNoContent)
	refused := k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/submit", k.Open, map[string]any{})
	if refused.Code != http.StatusUnprocessableEntity || !strings.Contains(refused.Body, "Please answer the required questions, then submit again.") || sendState(k, send) == "submitted" {
		t.Fatalf("a client submitted without the required document: %d %s", refused.Code, refused.Body)
	}
	up := k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/uploads", k.Open, &form{
		fields: map[string]string{"question_id": "papers"}, fileName: "statement.pdf", data: samplePDF,
	}), http.StatusCreated)
	fileID := k.str(up, "file_id")
	k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/submit", k.Open, map[string]any{}), http.StatusOK)

	t.Run("form post", func(t *testing.T) {
		p, lead := documentsVisitor(k, "form")
		page := documentsPage(k, p, lead)
		for _, gone := range []string{`type="file"`, "data-field-file", "Papers for the lawyer", "Receipts you kept", "A paper that names them"} {
			if strings.Contains(page.Body, gone) {
				t.Fatalf("the public questionnaire still shows %q: %s", gone, page.Body)
			}
		}
		for _, kept := range []string{"Anyone else involved", "How did you hear about us?", documentsLine} {
			if !strings.Contains(page.Body, kept) {
				t.Fatalf("the public questionnaire lost %q: %s", kept, page.Body)
			}
		}
		f := publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
		for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("answer"), "phone": k.phone(), "situation": "A sample question.", "referral": "another lawyer", "consent": "true"} {
			f.set(t, name, value)
		}
		for _, name := range []string{"papers", "papers.__ref", "receipts.0.receipt", "receipts.0.receipt.__ref", "others.0.proof", "others.0.proof.__ref"} {
			f.values.Set(name, fileID)
		}
		done := k.want(p.browser("POST", "", &f), http.StatusOK)
		if !strings.Contains(done.Body, "Your answers have been submitted.") || !strings.Contains(done.Body, documentsLine) {
			t.Fatalf("the submitted page: %s", done.Body)
		}
		if sendState(k, lead) != "submitted" || documentAnswers(k, lead) != 0 {
			t.Fatalf("state %s, document answers %d", sendState(k, lead), documentAnswers(k, lead))
		}
		if strings.Contains(k.moduleString(`SELECT COALESCE(string_agg(value_json, ' '), '') FROM answers WHERE send_id=$1`, lead), fileID) {
			t.Fatal("the posted file id was saved in an answer")
		}
		if flags(k, lead, "Referred by another lawyer.") != 1 || flags(k, lead, "No document was given.") != 0 {
			t.Fatalf("flags: referral %d, document %d", flags(k, lead, "Referred by another lawyer."), flags(k, lead, "No document was given."))
		}
	})

	t.Run("JSON post", func(t *testing.T) {
		p, lead := documentsVisitor(k, "json")
		documentsPage(k, p, lead)
		answers := map[string]any{}
		for id, a := range typed {
			answers[id] = a
		}
		answers["papers"] = map[string]any{"value": fileID}
		bad := p.do(http.MethodPost, "/p/intake/api/public/questionnaire", map[string]any{"step_token": p.tok, "lead_id": lead, "answers": answers})
		if bad.Code != http.StatusUnprocessableEntity || !strings.Contains(bad.Body, notInThisForm) {
			t.Fatalf("a JSON file id for the document question: %d %s", bad.Code, bad.Body)
		}
		if sendState(k, lead) == "submitted" || k.moduleCount(`SELECT count(*) FROM answers WHERE send_id=$1`, lead) != 0 {
			t.Fatal("the refused post saved answers")
		}
		delete(answers, "papers")
		k.want(p.do(http.MethodPost, "/p/intake/api/public/questionnaire", map[string]any{"step_token": p.tok, "lead_id": lead, "answers": answers}), http.StatusOK)
		if sendState(k, lead) != "submitted" || documentAnswers(k, lead) != 0 {
			t.Fatalf("state %s, document answers %d", sendState(k, lead), documentAnswers(k, lead))
		}
		if flags(k, lead, "Referred by another lawyer.") != 0 || flags(k, lead, "No document was given.") != 0 {
			t.Fatal("a flag was written for an answer that matches no rule")
		}
	})
}

// The core refuses a file upload made with a public page's credential, now that the
// upload operations are out of public_operations. An operation still listed answers.
func TestPublicPageCannotUploadFiles(t *testing.T) {
	k := installed(t)
	k.firm()
	var current atomic.Value
	k.publicRequestStep = func(step string) { current.Store(step) }
	k.enablePublic()
	p, lead := documentsVisitor(k, "upload")
	documentsPage(k, p, lead)
	step, _ := current.Load().(string)
	if step == "" {
		t.Fatal("the core sent no public page credential")
	}
	matter := k.moduleString(`SELECT matter_id FROM form_sends WHERE id=$1`, lead)
	call := func(method, path string, body any, bearer string, withStep bool) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rd = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, k.modCore+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if withStep {
			req.Header.Set(modulekit.PublicStepHeader, step)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, string(raw)
	}
	upload := map[string]any{"matter_id": matter, "name": "statement.pdf", "size": len(samplePDF), "content_type": "application/pdf"}
	uploads := k.Count(`SELECT count(*) FROM core.files WHERE matter_id = $1`, matter)
	for name, c := range map[string]struct {
		bearer   string
		withStep bool
	}{
		"module token with the page credential": {k.modToken, true},
		"the page credential alone":             {step, false},
	} {
		// The module's own calls carry both; that pair still reaches a listed operation.
		if c.withStep {
			if code, body := call(http.MethodGet, "/api/v1/practice-areas", nil, c.bearer, c.withStep); code != http.StatusOK {
				t.Fatalf("%s: an operation still in public_operations: %d %s", name, code, body)
			}
		}
		for _, r := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/file-uploads"},
			{http.MethodGet, "/api/v1/file-uploads/sample-upload"},
			{http.MethodPut, "/api/v1/file-uploads/sample-upload"},
			{http.MethodPost, "/api/v1/file-uploads/sample-upload/complete"},
		} {
			code, body := call(r.method, r.path, upload, c.bearer, c.withStep)
			if code != http.StatusForbidden || !strings.Contains(body, "scope_denied") || !strings.Contains(body, "public_operations") {
				t.Fatalf("%s: %s %s: %d %s", name, r.method, r.path, code, body)
			}
		}
	}
	if k.Count(`SELECT count(*) FROM core.files WHERE matter_id = $1`, matter) != uploads {
		t.Fatal("a refused upload wrote a file")
	}
}
