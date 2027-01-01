package acceptance

import (
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// All faults and counters sit on the module's loopback core connection.
type formsFixTransport struct {
	mu        sync.Mutex
	failCheck bool
	failZone  bool
	counts    map[string]int
}

func (f *formsFixTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	f.mu.Lock()
	if f.counts == nil {
		f.counts = map[string]int{}
	}
	f.counts[r.Method+" "+r.URL.Path]++
	fail := f.failCheck && r.URL.Path == "/api/v1/client-access" && r.Method == http.MethodGet
	fail = fail || f.failZone && (r.URL.Path == "/api/v1/firm-profile" || r.URL.Path == "/api/v1/settings/firm.time_zone")
	f.mu.Unlock()
	if fail {
		return nil, errors.New("synthetic portal check outage")
	}
	return http.DefaultTransport.RoundTrip(r)
}
func (f *formsFixTransport) count(method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[method+" "+path]
}

func TestFormsFix1Delivery(t *testing.T) {
	for _, scenario := range []string{"active", "missing account", "inactive", "failed grant", "check refused", "check outage"} {
		t.Run(scenario, func(t *testing.T) {
			k := newKit(t)
			transport := &formsFixTransport{failCheck: scenario == "check outage"}
			k.coreHTTP = &http.Client{Transport: transport}
			k.Install(k.signed)
			switch scenario {
			case "failed grant":
				k.want(k.decide("client_access:write"), http.StatusOK)
			case "check refused":
				k.want(k.decide("client_access:read"), http.StatusOK)
			default:
				k.ApproveAll("intake")
			}
			k.firm()
			firmName := "Example Law LLC (Testcounty)"
			k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/firm.name", map[string]any{"value": firmName})
			contact := k.ClientContact
			switch scenario {
			case "missing account", "failed grant":
				email := ""
				if scenario == "failed grant" {
					email = k.email("questionnaire")
				}
				contact = k.person("Avery", "Sample", email, "")
				k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": k.Open, "contact_id": contact, "role": "client"})
			case "inactive":
				k.Admin.Must(http.StatusOK, "POST", "/api/v1/users/"+k.Client.ID+"/deactivate", nil)
			}
			page := browserGet(t, k, coretest.Staff, "/matter/send?matter_id="+k.Open, k.Open)
			f := browserFormAt(t, page, "/api/sends")
			browserField(t, &f, "contact_id", contact)
			before := len(k.Mail.Messages())
			beforeCalls := transport.count(http.MethodPost, "/api/v1/mail/messages")
			result := html.UnescapeString(browserPost(t, k, k.Staff, f, http.StatusOK))
			if scenario == "active" {
				if len(k.Mail.Messages()) != before+1 {
					t.Fatalf("no email: %s", result)
				}
				msg, err := mail.ReadMessage(strings.NewReader(k.Mail.Messages()[before].Data))
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(msg.Body)
				if msg.Header.Get("Subject") != firmName+": your questionnaire is ready" || !strings.Contains(string(body), "Sign in to your client portal and open your questionnaire. Your answers save as you go, so you can finish later.") || !strings.Contains(string(body), "/portal/intake/questionnaire") {
					t.Fatalf("email copy: %s\n%s", msg.Header.Get("Subject"), body)
				}
			} else {
				if !strings.Contains(result, "No email was sent because this client can't sign in to the portal yet.") || strings.Contains(result, "An email with the portal link was sent") {
					t.Fatalf("unclear result: %s", result)
				}
				if len(k.Mail.Messages()) != before || transport.count(http.MethodPost, "/api/v1/mail/messages") != beforeCalls {
					t.Fatal("mail called without active access")
				}
			}
			browserPost(t, k, k.Staff, f, http.StatusOK)
			if k.moduleCount(`SELECT count(*) FROM form_sends`) != 1 || len(k.Mail.Messages()) > before+1 {
				t.Fatal("delivery replay duplicated work")
			}
		})
	}
}

// Both requests carry exactly the controls parsed from the same browser page.
func browserDoublePost(t *testing.T, k *kit, u *coretest.User, f renderedForm) string {
	t.Helper()
	type response struct {
		body   string
		status int
		err    error
	}
	results := make(chan response, 2)
	gate := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			<-gate
			req, err := http.NewRequest(http.MethodPost, k.URL+f.action, strings.NewReader(f.fields.Encode()))
			if err != nil {
				results <- response{err: err}
				return
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			resp, err := u.HTTP.Do(req)
			if err != nil {
				results <- response{err: err}
				return
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			results <- response{string(raw), resp.StatusCode, err}
		}()
	}
	close(gate)
	first, second := <-results, <-results
	for _, r := range []response{first, second} {
		if r.err != nil || r.status != http.StatusOK {
			t.Fatalf("browser double click: %d %v: %s", r.status, r.err, r.body)
		}
	}
	if first.body != second.body {
		t.Fatal("concurrent replay changed the result")
	}
	return first.body
}

func TestFormsFix1BrowserReplays(t *testing.T) {
	k := installed(t)
	k.firm()
	page := browserGet(t, k, coretest.Admin, "/forms/new", "")
	f := browserFormAt(t, page, "/api/forms")
	if f.fields.Get("idempotency_key") == "" {
		t.Fatal("create key missing")
	}
	browserField(t, &f, "edit.definition.title", "General firm questions")
	browserClick(t, &f, "save")
	first := browserDoublePost(t, k, k.Admin, f)
	id := browserFormID(t, first)
	if replay := browserPost(t, k, k.Admin, f, http.StatusOK); replay != first {
		t.Fatal("create replay changed result")
	}
	if k.moduleCount(`SELECT count(*) FROM forms WHERE id=$1`, id) != 1 || k.moduleCount(`SELECT count(*) FROM form_versions WHERE form_id=$1`, id) != 1 {
		t.Fatal("create duplicated rows")
	}
	browserField(t, &f, "edit.definition.title", "Changed details")
	browserPost(t, k, k.Admin, f, http.StatusConflict)
	page = browserGet(t, k, coretest.Admin, "/forms/"+id, "")
	save := browserFormAt(t, page, "/api/forms/"+id)
	copyForm := browserFormAt(t, page, "/copy")
	if save.fields.Get("idempotency_key") == "" || copyForm.fields.Get("idempotency_key") == "" || save.fields.Get("idempotency_key") == copyForm.fields.Get("idempotency_key") {
		t.Fatal("independent keys missing")
	}
	browserField(t, &save, "edit.definition.title", "General firm questions revised")
	browserClick(t, &save, "save")
	first = browserDoublePost(t, k, k.Admin, save)
	if replay := browserPost(t, k, k.Admin, save, http.StatusOK); replay != first {
		t.Fatal("version replay changed result")
	}
	if k.moduleCount(`SELECT count(*) FROM form_versions WHERE form_id=$1`, id) != 2 {
		t.Fatal("version duplicated rows")
	}
	first = browserDoublePost(t, k, k.Admin, copyForm)
	copyID := browserFormID(t, first)
	// Change the source after copying. Replay must still return the first copy.
	page = browserGet(t, k, coretest.Admin, "/forms/"+id, "")
	save = browserFormAt(t, page, "/api/forms/"+id)
	browserField(t, &save, "edit.definition.title", "General firm questions updated")
	browserClick(t, &save, "save")
	browserPost(t, k, k.Admin, save, http.StatusOK)
	if replay := browserPost(t, k, k.Admin, copyForm, http.StatusOK); replay != first {
		t.Fatal("copy replay changed result")
	}
	if k.moduleCount(`SELECT count(*) FROM forms WHERE title='General firm questions revised copy'`) != 1 || k.moduleCount(`SELECT count(*) FROM form_versions WHERE form_id=$1`, copyID) != 1 {
		t.Fatal("copy duplicated rows")
	}
}

func TestFormsFix1StaffAnswerRoute(t *testing.T) {
	k := installed(t)
	k.firm()
	page := browserGet(t, k, coretest.Admin, "/forms/new", "")
	f := browserFormAt(t, page, "/api/forms")
	browserField(t, &f, "edit.definition.tracks.0.screens.0.fields.0.id", "staff_note")
	browserField(t, &f, "edit.definition.tracks.0.screens.0.fields.0.label", "Staff note")
	browserField(t, &f, "edit.definition.tracks.0.screens.0.fields.0.audiences", "staff")
	browserClick(t, &f, "save")
	id := browserFormID(t, browserPost(t, k, k.Admin, f, http.StatusOK))
	page = browserGet(t, k, coretest.Staff, "/matter/send?matter_id="+k.Open, k.Open)
	f = browserFormAt(t, page, "/api/sends")
	browserField(t, &f, "form_id", id)
	browserPost(t, k, k.Staff, f, http.StatusOK)
	send := k.moduleString(`SELECT id FROM form_sends LIMIT 1`)
	k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/answers/staff_note", "", map[string]any{"value": "Client write"}), http.StatusForbidden)
	if k.moduleCount(`SELECT count(*) FROM answers`) != 0 {
		t.Fatal("client wrote staff answer")
	}
	page = browserGet(t, k, coretest.Staff, "/matter/answers/"+send, k.Open)
	f = browserFormAt(t, page, "/answers/staff_note")
	browserField(t, &f, "staff_note", "Staff review")
	browserPost(t, k, k.Staff, f, http.StatusOK)
	k.want(k.do(coretest.Staff, "POST", "/api/sends/"+send+"/answers/staff_note", k.Open, map[string]any{"value": "Updated staff review"}), http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM answer_edits WHERE editor_role='staff'`) != 2 {
		t.Fatal("staff edit not audited")
	}
	paths := k.moduleDoc()["paths"].(map[string]any)
	op := paths["/api/sends/{id}/answers/{question_id}"].(map[string]any)["post"].(map[string]any)
	raw, _ := json.Marshal(op["x-roles"])
	if strings.Contains(string(raw), "client") {
		t.Fatal("OpenAPI permits client single-answer edits")
	}
}

func TestFormsFix1ClientSelectionAndDates(t *testing.T) {
	k := newKitAt(t, time.Date(2026, time.December, 9, 1, 4, 0, 0, time.UTC))
	transport := &formsFixTransport{}
	k.coreHTTP = &http.Client{Transport: transport}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	otherContact := k.person("Riley", "Placeholder", "", "")
	for _, contact := range []string{k.ClientContact, k.ClientContact, otherContact} {
		if contact == otherContact {
			k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": k.Open, "contact_id": contact, "role": "client"})
		}
		page := browserGet(t, k, coretest.Staff, "/matter/send?matter_id="+k.Open, k.Open)
		f := browserFormAt(t, page, "/api/sends")
		browserField(t, &f, "contact_id", contact)
		if k.moduleCount(`SELECT count(*) FROM form_sends`) != 0 {
			page = browserPost(t, k, k.Staff, f, http.StatusConflict)
			f = browserFormAt(t, page, "/api/sends")
			f.fields.Set("send_again", "true")
		}
		browserPost(t, k, k.Staff, f, http.StatusOK)
	}
	send := k.moduleString(`SELECT id FROM form_sends WHERE contact_id=$1 LIMIT 1`, k.ClientContact)
	if _, err := k.ModuleDB("intake").Exec(`UPDATE form_sends SET state='submitted' WHERE id=$1`, send); err != nil {
		t.Fatal(err)
	}
	meBefore := transport.count(http.MethodGet, "/api/v1/me")
	matterBefore := transport.count(http.MethodGet, "/api/v1/matters/"+k.Open)
	page := browserGet(t, k, coretest.ClientRole, "/client/questionnaire", "")
	if transport.count(http.MethodGet, "/api/v1/me") != meBefore+1 {
		t.Fatal("client identity not read exactly once")
	}
	if transport.count(http.MethodGet, "/api/v1/matters/"+k.Open) != matterBefore+4 {
		t.Fatal("loaded sends for another contact or omitted sendAccess checks")
	}
	if strings.Count(page, ", sent Dec. 8, 2026,") != 2 || !strings.Contains(page, "Waiting for your answers") || !strings.Contains(page, "Submitted") {
		t.Fatalf("client list dates and states: %s", page)
	}
	// Sent here for one matter, the client lands on the questionnaire that still waits.
	waiting := k.moduleString(`SELECT id FROM form_sends WHERE contact_id=$1 AND state='sent'`, k.ClientContact)
	direct := k.want(k.do(coretest.ClientRole, "GET", "/client/questionnaire?matter_id="+k.Open, k.Open, nil), http.StatusOK).Body
	if !strings.Contains(direct, waiting) || !strings.Contains(direct, ">Submit questionnaire</button>") || strings.Contains(direct, "Choose a questionnaire.") {
		t.Fatalf("one waiting questionnaire didn't open: %s", direct)
	}
	transport.mu.Lock()
	transport.failZone = true
	transport.mu.Unlock()
	fallback := browserGet(t, k, coretest.ClientRole, "/client/questionnaire", "")
	if strings.Count(fallback, ", sent Dec. 9, 2026,") != 2 {
		t.Fatalf("UTC fallback dates: %s", fallback)
	}
	other := k.moduleString(`SELECT id FROM form_sends WHERE contact_id=$1`, otherContact)
	k.want(k.do(coretest.ClientRole, "GET", "/client/questionnaire?send_id="+other, "", nil), http.StatusNotFound)
}
