package acceptance

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// E03: a firm's request for details reaches the linked client in the portal, the
// client can amend the form, and the resubmission returns the revision to its
// reviewer with the earlier history preserved.
func TestE03DetailsRequestsSurfaceToClient(t *testing.T) {
	k := installed(t)
	k.firm()
	// Batch 1's synthetic fixture matter name.
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/matters/"+k.Open, map[string]any{"name": "Sample v. Placeholder"})

	// The client submits the General intake questionnaire with an attachment.
	send := k.sendForm("", k.Open, k.ClientContact)
	pdf := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n")
	up := k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/uploads", k.Open, &form{
		fields: map[string]string{"question_id": "papers"}, fileName: "filing-exhibit.pdf", data: pdf,
	}), http.StatusCreated)
	fileID := k.str(up, "file_id")
	k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/autosave", k.Open, map[string]any{
		"answers": map[string]any{
			"first_name": map[string]any{"value": "Avery"},
			"last_name":  map[string]any{"value": "Sample"},
			"email":      map[string]any{"value": "avery.sample@example.test"},
			"phone":      map[string]any{"value": "+15555550100"},
			"situation":  map[string]any{"value": "A sample contract dispute in 2026."},
			"consent":    map[string]any{"value": true},
		},
	}), http.StatusNoContent)
	k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/submit", k.Open, map[string]any{}), http.StatusOK)

	// The firm asks for the filing county. The matter note and the client email stay,
	// and the request is now kept for the client's portal.
	const message = "ATLAS-307 Please confirm filing county"
	beforeMail := len(k.Mail.Messages())
	k.want(k.do(coretest.Staff, "POST", "/api/matters/"+k.Open+"/request-details", k.Open, map[string]any{
		"message": message, "idempotency_key": "e03-atlas-307",
	}), http.StatusCreated)
	if !strings.Contains(k.Staff.Must(http.StatusOK, "GET", "/api/v1/notes?matter_id="+k.Open, nil).Body, message) {
		t.Fatal("request details did not save the matter note")
	}
	mailed := false
	for _, m := range k.Mail.Messages()[beforeMail:] {
		if strings.Contains(m.Data, message) {
			mailed = true
		}
	}
	if !mailed {
		t.Fatal("the request email with the portal link did not reach the client")
	}
	if k.moduleCount(`SELECT count(*) FROM details_requests WHERE matter_id=$1 AND contact_id=$2 AND message=$3 AND answered_at IS NULL`, k.Open, k.ClientContact, message) != 1 {
		t.Fatal("the request was not kept for the client party")
	}

	// A retry with the same idempotency key keeps the request once.
	k.want(k.do(coretest.Staff, "POST", "/api/matters/"+k.Open+"/request-details", k.Open, map[string]any{
		"message": message, "idempotency_key": "e03-atlas-307",
	}), http.StatusCreated)
	if k.moduleCount(`SELECT count(*) FROM details_requests WHERE matter_id=$1`, k.Open) != 1 {
		t.Fatal("a retried request duplicated the row")
	}

	// Reload before resubmission: opening the portal tab directly (without send_id)
	// and with send_id both show the request text, the amend link, and the attachment.
	for _, p := range []string{"/client/questionnaire", "/client/questionnaire?send_id=" + send} {
		page := browserGet(t, k, coretest.ClientRole, p, "")
		if !strings.Contains(page, message) || !strings.Contains(page, "Amend your answers") || !strings.Contains(page, `href="#questionnaire-form"`) || !strings.Contains(page, "filing-exhibit.pdf") {
			t.Fatalf("the client page (%s) did not show the request and attachment: %s", p, page)
		}
	}
	view := k.want(k.do(coretest.ClientRole, "GET", "/api/sends/"+send, k.Open, nil), http.StatusOK)
	if !strings.Contains(view.Body, message) {
		t.Fatalf("the send view omitted the request: %s", view.Body)
	}
	// Reload before resubmission on staff screens: matter Questionnaires tab, answers
	// review screen, and Intake home Submitted queue all reflect the state accurately.
	staffPage := browserGet(t, k, coretest.Staff, "/matter/questionnaires?matter_id="+k.Open, k.Open)
	if !strings.Contains(staffPage, message) || !strings.Contains(staffPage, "Requested and not yet answered") {
		t.Fatalf("the staff page did not show the outstanding request: %s", staffPage)
	}
	answersBefore := browserGet(t, k, coretest.Staff, "/matter/answers/"+send, k.Open)
	if !strings.Contains(answersBefore, message) {
		t.Fatalf("the answers review page did not show the outstanding request: %s", answersBefore)
	}
	homeBefore := browserGet(t, k, coretest.Staff, "/home", "")
	if strings.Count(homeBefore, `data-send="`+send+`"`) != 1 {
		t.Fatalf("the submitted queue before resubmission did not show the send once: %s", homeBefore)
	}

	// Autosave does not answer the request: the client is still amending, and a reload
	// keeps both the request banner and the autosaved draft.
	k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "situation", "A sample contract dispute in Testcounty. Filing county confirmed."), http.StatusNoContent)
	if k.moduleCount(`SELECT count(*) FROM details_requests WHERE matter_id=$1 AND answered_at IS NOT NULL`, k.Open) != 0 {
		t.Fatal("autosave answered the request")
	}
	reloaded := browserGet(t, k, coretest.ClientRole, "/client/questionnaire?send_id="+send, "")
	if !strings.Contains(reloaded, message) || !strings.Contains(reloaded, "Testcounty") || !strings.Contains(reloaded, "filing-exhibit.pdf") {
		t.Fatalf("reload before resubmission lost request, amendment, or attachment: %s", reloaded)
	}

	// A staff edit on an answer does not resolve the client's details request.
	k.want(k.do(coretest.Staff, "POST", "/api/sends/"+send+"/answers/referral", k.Open, map[string]any{"value": "Website"}), http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM details_requests WHERE matter_id=$1 AND answered_at IS NOT NULL`, k.Open) != 0 {
		t.Fatal("a staff edit answered the client's details request")
	}

	// The client resubmits through the rendered browser form: the revision returns to
	// the reviewer, the request is answered, and attachments and previously valid
	// answers survive.
	submitForm := browserFormAt(t, reloaded, "/api/sends/"+send+"/submit")
	browserField(t, &submitForm, "situation", "A sample contract dispute in Testcounty. Filing county confirmed.")
	submittedHTML := browserPost(t, k, k.As(coretest.ClientRole), submitForm, http.StatusOK)
	if !strings.Contains(submittedHTML, "Your answers have been submitted") {
		t.Fatalf("client resubmit confirmation missing: %s", submittedHTML)
	}
	if k.moduleCount(`SELECT count(*) FROM details_requests WHERE matter_id=$1 AND contact_id=$2 AND answered_at IS NOT NULL`, k.Open, k.ClientContact) != 1 {
		t.Fatal("the client resubmission did not answer the request")
	}

	// Reload after resubmission: the request is cleared on the client's API view and
	// pages, while the amended answer, previously valid answers, and attachment persist.
	afterView := k.want(k.do(coretest.ClientRole, "GET", "/api/sends/"+send, k.Open, nil), http.StatusOK)
	if strings.Contains(afterView.Body, message) {
		t.Fatalf("the answered request is still in the send view: %s", afterView.Body)
	}
	for _, preserved := range []string{"Avery", "Sample", "avery.sample@example.test", "+15555550100", "Testcounty", fileID} {
		if !strings.Contains(afterView.Body, preserved) {
			t.Fatalf("resubmission lost preserved answer or attachment %q: %s", preserved, afterView.Body)
		}
	}
	if k.moduleCount(`SELECT count(*) FROM uploads WHERE send_id=$1 AND file_id=$2`, send, fileID) != 1 {
		t.Fatal("resubmission lost the uploaded attachment row")
	}
	for _, p := range []string{"/client/questionnaire", "/client/questionnaire?send_id=" + send} {
		page := browserGet(t, k, coretest.ClientRole, p, "")
		if strings.Contains(page, message) {
			t.Fatalf("the answered request is still shown to the client on %s", p)
		}
		if !strings.Contains(page, "Testcounty") || !strings.Contains(page, "Avery") || !strings.Contains(page, "filing-exhibit.pdf") {
			t.Fatalf("reload after resubmission lost revised answer, valid answer, or attachment on %s: %s", p, page)
		}
	}

	// The prior history survives: the client's amendment is audited against the
	// original answer, and the firm reads both plus the preserved answers/attachment
	// on the answers page, with the outstanding request cleared.
	answers := browserGet(t, k, coretest.Staff, "/matter/answers/"+send, k.Open)
	if strings.Contains(answers, message) {
		t.Fatalf("the answered request is still shown on the answers page: %s", answers)
	}
	for _, word := range []string{"Edit history", "A sample contract dispute in 2026.", "Testcounty", "(client)", "Avery", "Sample", "avery.sample@example.test", "Uploaded document"} {
		if !strings.Contains(answers, word) {
			t.Fatalf("the answers page omitted %q: %s", word, answers)
		}
	}

	// Reload after resubmission on staff queues: the Submitted queue and matter tab
	// each show the revised response once, with the request cleared.
	home := browserGet(t, k, coretest.Staff, "/home", "")
	if strings.Count(home, `data-send="`+send+`"`) != 1 {
		t.Fatalf("the submitted queue does not show the send once: %s", home)
	}
	if !strings.Contains(home, "Sample v. Placeholder") {
		t.Fatalf("the submitted queue omitted the matter: %s", home)
	}
	matterPage := browserGet(t, k, coretest.Staff, "/matter/questionnaires?matter_id="+k.Open, k.Open)
	if strings.Count(matterPage, "/matter/answers/"+send) != 1 {
		t.Fatalf("the matter tab does not show the send once: %s", matterPage)
	}
	if strings.Contains(matterPage, message) {
		t.Fatal("the answered request is still shown on the matter tab")
	}
}

// E03 failure paths: an empty message is refused, a matter with no client party keeps
// the note but shows the request to no one, and a request on one matter does not
// surface on another matter's questionnaire.
func TestE03DetailsRequestsScopingAndFailures(t *testing.T) {
	k := installed(t)
	k.firm()

	// An empty message is refused and saves nothing.
	k.want(k.do(coretest.Staff, "POST", "/api/matters/"+k.Open+"/request-details", k.Open, map[string]any{"message": "   "}), http.StatusUnprocessableEntity)
	if k.moduleCount(`SELECT count(*) FROM details_requests WHERE matter_id=$1`, k.Open) != 0 {
		t.Fatal("an empty request was saved")
	}

	const first = "ATLAS-307 Please confirm filing county"
	send := k.sendForm("", k.Open, k.ClientContact)
	k.want(k.do(coretest.Staff, "POST", "/api/matters/"+k.Open+"/request-details", k.Open, map[string]any{"message": first}), http.StatusCreated)

	// A matter with no client party keeps the note, tells staff nothing is shown yet,
	// and saves no portal row.
	profile := k.Admin.Must(http.StatusOK, "GET", "/api/v1/firm-profile", nil)
	zone, _ := profile.JSON["time_zone"].(string)
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	solo, _ := k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
		"name": "No Party v. Nobody", "practice_area_id": k.PracticeArea, "billing_type": "hourly",
		"opened_on": time.Now().In(loc).Format(time.DateOnly),
	}).JSON["id"].(string)
	res := k.want(k.do(coretest.Staff, "POST", "/api/matters/"+solo+"/request-details", solo, map[string]any{"message": "ATLAS-000 Nobody to ask"}), http.StatusCreated)
	if !strings.Contains(res.Body, "no client recipient") {
		t.Fatalf("a matter with no client party did not say so: %s", res.Body)
	}
	if k.moduleCount(`SELECT count(*) FROM details_requests WHERE matter_id=$1`, solo) != 0 {
		t.Fatal("a matter with no client party saved a portal row")
	}
	if !strings.Contains(k.Staff.Must(http.StatusOK, "GET", "/api/v1/notes?matter_id="+solo, nil).Body, "ATLAS-000") {
		t.Fatal("a matter with no client party lost the matter note")
	}

	// A second matter with the same client keeps its own request to itself.
	const second = "ATLAS-999 Please confirm the second matter"
	other := k.openMatter("Sample v. Placeholder Two", k.ClientContact, k.PracticeArea)
	otherSend := k.sendForm("", other, k.ClientContact)
	k.want(k.do(coretest.Staff, "POST", "/api/matters/"+other+"/request-details", other, map[string]any{"message": second}), http.StatusCreated)

	page := browserGet(t, k, coretest.ClientRole, "/client/questionnaire?send_id="+send, "")
	if !strings.Contains(page, first) || strings.Contains(page, second) {
		t.Fatalf("the first matter's questionnaire leaked or lost its request: %s", page)
	}
	page = browserGet(t, k, coretest.ClientRole, "/client/questionnaire?send_id="+otherSend, "")
	if !strings.Contains(page, second) || strings.Contains(page, first) {
		t.Fatalf("the second matter's questionnaire leaked or lost its request: %s", page)
	}
	// With two open sends across two matters, the client portal list surfaces each
	// matter's request inline beside its link.
	list := browserGet(t, k, coretest.ClientRole, "/client/questionnaire", "")
	if !strings.Contains(list, first) || !strings.Contains(list, second) {
		t.Fatalf("the client questionnaire list omitted a request: %s", list)
	}
}
