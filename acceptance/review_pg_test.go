package acceptance

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Empty matter context is deliberate: each request must reach Intake's own wall
// and ownership check, rather than being refused while minting a context token.
func TestReviewSendWallsAndOwnership(t *testing.T) {
	k := installed(t)
	k.firm()
	k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": k.Walled, "contact_id": k.ClientContact, "role": "client"})
	walled := k.sendForm("", k.Walled, k.ClientContact)
	other := k.person("Riley", "Placeholder", k.email("other"), k.phone())
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": k.Open, "contact_id": other, "role": "client"})
	unowned := k.sendForm("", k.Open, other)
	for _, target := range []struct{ who, send, matter string }{
		{coretest.Staff, walled, k.Walled}, {coretest.ClientRole, unowned, k.Open},
	} {
		for _, route := range []struct {
			method, path string
			body         any
		}{
			{"GET", "", nil},
			{"GET", "/answers/ssn", nil},
			{"POST", "/answers", map[string]any{"answers": map[string]any{"situation": map[string]any{"value": "Refused"}}}},
			{"POST", "/autosave", map[string]any{"answers": map[string]any{"situation": map[string]any{"value": "Refused"}}}},
			{"POST", "/answers/situation", map[string]any{"value": "Refused"}},
			{"POST", "/submit", map[string]any{}},
			{"POST", "/uploads", &form{fields: map[string]string{"question_id": "papers"}, fileName: "sample.pdf", data: []byte("%PDF-1.4\n%%EOF\n")}},
			{"DELETE", "/uploads/unknown", nil},
		} {
			r := k.do(target.who, route.method, "/api/sends/"+target.send+route.path, "", route.body)
			want := http.StatusNotFound
			if target.who == coretest.ClientRole && route.method == http.MethodPost && route.path == "/answers/situation" {
				want = http.StatusForbidden
			}
			if r.Code != want {
				t.Errorf("%s %s %s: %d want %d: %s", target.who, route.method, route.path, r.Code, want, r.Body)
			}
		}
	}
	if k.moduleCount(`SELECT count(*) FROM answers WHERE send_id IN ($1,$2)`, walled, unowned) != 0 {
		t.Fatal("refused request wrote an answer")
	}
	for _, who := range []string{coretest.Staff, coretest.ClientRole} {
		r := k.do(who, "POST", "/api/matters/"+k.Walled+"/questionnaires", "", map[string]any{"contact_id": k.ClientContact})
		if r.Code != http.StatusNotFound && r.Code != http.StatusForbidden {
			t.Fatalf("send create %s: %d %s", who, r.Code, r.Body)
		}
	}
}

func TestReviewPhoneAndHomeWalls(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	made := k.want(k.postPhone(coretest.Attorney, phoneIn{email: k.email("wall"), phone: k.phone(), method: "check"}), http.StatusCreated)
	id, matter := k.str(made, "id"), k.str(made, "matter_id")
	send := k.sendForm("", matter, k.str(made, "contact_id"))
	k.want(k.saveAnswer(coretest.Attorney, send, matter, "already_represented", true), http.StatusNoContent)
	k.submitQuestionnaire(coretest.Attorney, send, matter)
	k.Wall(matter, k.Attorney)
	for _, route := range []struct{ method, path string }{
		{"GET", "/api/phone-intake/" + id}, {"GET", "/phone-intake/" + id},
		{"POST", "/api/phone-intake/" + id + "/portal-retry"}, {"POST", "/api/calls/" + id + "/portal"},
	} {
		for _, who := range []string{coretest.Staff, coretest.ClientRole} {
			r := k.do(who, route.method, route.path, "", map[string]any{})
			if r.Code != http.StatusNotFound && r.Code != http.StatusForbidden {
				t.Errorf("%s %s: %d %s", who, route.path, r.Code, r.Body)
			}
		}
	}
	widget := k.want(k.do(coretest.Staff, "GET", "/api/widget/week", "", nil), http.StatusOK)
	if widget.JSON["calls"] != float64(0) {
		t.Fatalf("widget exposed walled intake count: %s", widget.Body)
	}
	k.want(k.do(coretest.Staff, "GET", "/matter/send?matter_id="+matter, "", nil), http.StatusNotFound)

	for _, path := range []string{"/api/home", "/home"} {
		r := k.want(k.do(coretest.Staff, "GET", path, "", nil), http.StatusOK)
		if strings.Contains(r.Body, send) || strings.Contains(r.Body, matter) || strings.Contains(r.Body, "already have a lawyer") {
			t.Errorf("walled home row: %s", r.Body)
		}
		denied := k.do(coretest.ClientRole, "GET", path, "", nil)
		if denied.Code != http.StatusForbidden {
			t.Errorf("client home %d", denied.Code)
		}
	}
}

func TestReviewUploadWallsAndOwnership(t *testing.T) {
	k := installed(t)
	k.firm()
	send := k.sendForm("", k.Open, k.ClientContact)
	up := k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/uploads", k.Open, &form{fields: map[string]string{"question_id": "papers"}, fileName: "sample.pdf", data: []byte("%PDF-1.4\n%%EOF\n")}), http.StatusCreated)
	upload := k.str(up, "id")

	k.Wall(k.Open, k.Attorney)
	for _, path := range []string{"/api/uploads/" + upload, "/api/sends/" + send + "/uploads/" + upload} {
		r := k.do(coretest.Staff, "DELETE", path, "", nil)
		if r.Code != http.StatusNotFound {
			t.Fatalf("wall delete: %d %s", r.Code, r.Body)
		}
	}
	// Reassigning a send to a different contact is sufficient to refuse even a
	// creator while they still have matter access.
	k.Wall(k.Open, k.Attorney, k.Admin, k.Staff, k.Client)
	other := k.person("Riley", "Placeholder", k.email("owner"), k.phone())
	if _, err := k.ModuleDB("intake").Exec(`UPDATE form_sends SET contact_id=$2 WHERE id=$1`, send, other); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/uploads/" + upload, "/api/sends/" + send + "/uploads/" + upload} {
		r := k.do(coretest.ClientRole, "DELETE", path, "", nil)
		if r.Code != http.StatusNotFound {
			t.Fatalf("ownership delete: %d %s", r.Code, r.Body)
		}
	}
}

func TestReviewAdminEditor(t *testing.T) {
	k := installed(t)
	k.firm()
	form := k.createForm()
	for _, who := range []string{coretest.Attorney, coretest.Staff, coretest.ClientRole, coretest.Accountant} {
		for _, rt := range []struct{ method, path string }{
			{"GET", "/forms"}, {"GET", "/forms/" + form}, {"GET", "/forms/" + form + "/preview"},
			{"GET", "/api/forms"}, {"POST", "/api/forms"}, {"GET", "/api/forms/" + form}, {"POST", "/api/forms/" + form},
			{"POST", "/api/forms/" + form + "/versions"}, {"GET", "/api/forms/" + form + "/preview"},
		} {
			r := k.do(who, rt.method, rt.path, "", map[string]any{})
			want := http.StatusForbidden
			if rt.method == http.MethodGet && (who == coretest.Attorney || who == coretest.Staff) {
				want = http.StatusOK
			}
			if r.Code != want {
				t.Errorf("%s %s: %d want %d", who, rt.path, r.Code, want)
			}
		}
	}
	page := k.want(k.do(coretest.Admin, "GET", "/forms", "", nil), http.StatusOK)
	for _, setting := range []string{"workday_start_hour", "workday_end_hour", "step_token_lifetime_minutes"} {
		if !strings.Contains(page.Body, setting) {
			t.Errorf("missing admin setting %s", setting)
		}
	}
}

func TestReviewPublicCSRFAndLimits(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	p := k.public("SyntheticPublic/2026")
	p.start()
	if p.moduleCSRF == "" {
		t.Fatal("page omitted session-bound CSRF")
	}
	for _, fake := range []string{"", "present"} {
		r := p.cl.Do("POST", "/p/intake/api/public/lead", map[string]any{"step_token": p.tok, "csrf": fake, "consent": true}, "X-Togavsu-Public-CSRF", "present", "X-CSRF-Token", p.csrf())
		if r.Code != http.StatusForbidden {
			t.Fatalf("forged CSRF: %d %s", r.Code, r.Body)
		}
	}
	other := k.public("SyntheticPublic/2026")
	other.start()
	p.moduleCSRF = other.moduleCSRF
	k.want(p.lead(k.email("csrf"), k.phone(), "Avery", "Sample"), http.StatusForbidden)
	p.start()
	k.setSetting("situation_length", "5")
	r := p.do("POST", "/p/intake/api/public/lead", map[string]any{"step_token": p.tok, "first_name": "Avery", "last_name": "Sample", "email": k.email("length"), "phone": k.phone(), "consent": true, "situation": "123456"})
	k.want(r, http.StatusUnprocessableEntity)
	if k.moduleCount(`SELECT count(*) FROM leads`) != 0 {
		t.Fatal("rejected request wrote a lead")
	}
}

func TestReviewPublicConcurrentBookingAndCompletion(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	p := k.public("SyntheticPublic/2026")
	p.start()
	a := k.str(k.want(p.lead(k.email("race-a"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	q := k.public("SyntheticPublic/2026")
	q.start()
	b := k.str(k.want(q.lead(k.email("race-b"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	listed := k.want(p.do("GET", "/p/intake/api/public/slots?step_token="+url.QueryEscape(p.tok), nil), http.StatusOK)
	var offered struct {
		Slots []slot `json:"slots"`
	}
	k.decode(listed, &offered)
	slots := offered.Slots
	var pick slot
	for _, sl := range slots {
		if sl.Format == "in_person" {
			pick = sl
			break
		}
	}
	if pick.Start == "" {
		t.Fatal("no in-person slot")
	}
	bodies := []map[string]any{
		{"step_token": p.tok, "lead_id": a, "date": pick.Date, "time": pick.Time, "format": "in_person"},
		{"step_token": q.tok, "lead_id": b, "date": pick.Date, "time": pick.Time, "format": "in_person"},
	}
	var wg sync.WaitGroup
	results := make([]coretest.Resp, 2)
	pubs := []*pub{p, q}
	gate := make(chan struct{})
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-gate
			results[i] = pubs[i].do("POST", "/p/intake/api/public/book", bodies[i])
		}(i)
	}
	close(gate)
	wg.Wait()
	successes := 0
	winner := 0
	for i, r := range results {
		if r.Code == http.StatusOK {
			successes++
			winner = i
			pubs[i].tok = k.str(r, "step_token")
		} else if r.Code != http.StatusConflict {
			t.Errorf("booking race %d %s", r.Code, r.Body)
		}
	}
	if successes != 1 {
		t.Fatalf("%d successful holds: pick=%+v results=%+v", successes, pick, results)
	}
	p = pubs[winner]
	lead := []string{a, b}[winner]
	beforeM, beforeP, beforeE := k.matters(), k.payments(), k.events()
	// Independent visitors carrying the same valid session credentials submit at
	// once. The atomic lead claim must allow only one logical conversion.
	p2 := *p
	results = make([]coretest.Resp, 2)
	pubs = []*pub{p, &p2}
	gate = make(chan struct{})
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-gate
			results[i] = pubs[i].do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": pubs[i].tok, "lead_id": lead, "amount_cents": feeCents})
		}(i)
	}
	close(gate)
	wg.Wait()
	successes = 0
	for _, r := range results {
		if r.Code == http.StatusCreated || r.Code == http.StatusOK {
			successes++
		} else if r.Code != http.StatusConflict {
			t.Errorf("completion race %d %s", r.Code, r.Body)
		}
	}
	if successes < 1 || k.matters() != beforeM+1 || k.events() != beforeE+1 || k.payments() != beforeP {
		t.Fatalf("conversion duplicated: results=%v matters=%d events=%d payments=%d", results, k.matters()-beforeM, k.events()-beforeE, k.payments()-beforeP)
	}
}

func TestReviewFeeChoices(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	k.enablePublic()
	for _, method := range []string{"waived", "pro_bono", "check", "cash"} {
		before := k.payments()
		r := k.want(k.postPhone(coretest.Staff, phoneIn{email: k.email(method), phone: k.phone(), method: method}), http.StatusCreated)
		matter := k.str(r, "matter_id")
		if method == "waived" || method == "pro_bono" {
			if k.payments() != before {
				t.Fatal("waiver created a payment")
			}
			label := "Waived (returning client)"
			if method == "pro_bono" {
				label = "Pro bono"
			}
			// Fee choices now share the single intake event (F11).
			if k.Count(`SELECT count(*) FROM core.events WHERE matter_id=$1 AND action='intake.call_taken' AND summary=$2`, matter, "Intake call. Consult fee: "+label) != 1 {
				t.Fatal("fee choice missing from the intake event")
			}
			if k.Count(`SELECT count(*) FROM core.events WHERE matter_id=$1 AND action='intake.call_taken'`, matter) != 1 {
				t.Fatal("fee choice created a second intake event")
			}
		} else if k.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND method=$2 AND status='completed'`, matter, method) != 1 {
			t.Fatal("staff payment method missing")
		}
	}
	p := k.public("SyntheticPublic/2026")
	p.start()
	lead := k.str(k.want(p.lead(k.email("public-method"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	k.publicBook(p, lead)
	for _, method := range []string{"check", "cash", "waived", "pro_bono"} {
		k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "lead_id": lead, "method": method}), http.StatusUnprocessableEntity)
	}
}

func TestReviewClientPageAutosave(t *testing.T) {
	k := installed(t)
	k.firm()
	send := k.sendForm("", k.Open, k.ClientContact)
	k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "situation", "Saved answer from the page."), http.StatusNoContent)
	page := k.want(k.do(coretest.ClientRole, "GET", "/client/questionnaire?matter_id="+k.Open, k.Open, nil), http.StatusOK)
	if !strings.Contains(page.Body, `name="context" value="`) || strings.Contains(page.Body, "/submit?context=") {
		t.Fatal("client form omitted its hidden context or exposed it in the submit URL")
	}
	if !strings.Contains(page.Body, "Saved answer from the page.") || !strings.Contains(page.Body, `name="send_id" value="`+send+`"`) {
		t.Fatal("client page omitted saved answer or send id")
	}
	action := `hx-post="`
	i := strings.Index(page.Body, action)
	if i < 0 {
		t.Fatal("no autosave action")
	}
	path := strings.SplitN(page.Body[i+len(action):], `"`, 2)[0]
	path = html.UnescapeString(path)
	csrf := html.UnescapeString(hiddenValue(page.Body, "csrf"))
	if csrf == "" || csrf == k.Client.CSRF {
		t.Fatal("frame omitted its module-bound session CSRF")
	}
	// Missing and another session's frame token must fail before autosave.
	otherPage := k.want(k.do(coretest.Staff, "GET", "/client/questionnaire?matter_id="+k.Open, k.Open, nil), http.StatusOK)
	for _, bad := range []string{"", html.UnescapeString(hiddenValue(otherPage.Body, "csrf"))} {
		invalid, err := http.NewRequest(http.MethodPost, k.URL+path, strings.NewReader(url.Values{"context": {html.UnescapeString(hiddenValue(page.Body, "context"))}, "csrf": {bad}, "situation": {"Must not save."}}.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		invalid.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		denied, err := k.Client.HTTP.Do(invalid)
		if err != nil {
			t.Fatal(err)
		}
		denied.Body.Close()
		if denied.StatusCode != http.StatusForbidden {
			t.Fatalf("missing/other-session frame CSRF: %d", denied.StatusCode)
		}
	}
	req, err := http.NewRequest(http.MethodPost, k.URL+path, strings.NewReader(url.Values{"context": {html.UnescapeString(hiddenValue(page.Body, "context"))}, "csrf": {csrf}, "__present": {"situation"}, "situation": {"Autosaved through rendered action."}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// Use the browser's cookie jar and rendered hidden context field, without
	// the test client's automatic CSRF header injection.
	if strings.Contains(path, "context=") {
		t.Fatal("autosave URL exposes the context token")
	}
	res, err := k.Client.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("rendered autosave action: %d", res.StatusCode)
	}
	if got := k.answer(coretest.ClientRole, send, k.Open, "situation"); got != "Autosaved through rendered action." {
		t.Fatalf("rendered action did not save: %s", got)
	}
}

func TestReviewPublicConflictHits(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.conflict("Avery Sample")
	k.conflict("Riley Placeholder")
	p := k.public("SyntheticPublic/2026")
	p.start()
	lead := k.str(k.want(p.lead(k.email("public-conflict"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	k.publicBook(p, lead)
	r := k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "lead_id": lead}), http.StatusCreated)
	if strings.Contains(r.Body, `"hits"`) || strings.Contains(r.Body, conflictReason) {
		t.Fatal("public result exposed hits")
	}
	staff := k.want(k.do(coretest.Staff, "GET", "/api/home", "", nil), http.StatusOK)
	if !strings.Contains(staff.Body, lead) || !strings.Contains(staff.Body, `"hits"`) {
		t.Fatalf("staff lost public hits: %s", staff.Body)
	}
	var conflicts struct {
		Hits []struct {
			Name string `json:"name"`
		} `json:"hits"`
	}
	raw := k.moduleString(`SELECT conflict_hits_json FROM leads WHERE id=$1`, lead)
	if err := json.Unmarshal([]byte(raw), &conflicts); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, hit := range conflicts.Hits {
		if hit.Name == "Riley Placeholder" {
			found = true
		}
	}
	if !found {
		t.Fatalf("public named-person check did not score Riley Placeholder: %s", raw)
	}
	// A later wall must remove the lead as well as its flags and submitted forms.
	k.Wall(k.str(r, "matter_id"), k.Attorney)
	if strings.Contains(k.want(k.do(coretest.Staff, "GET", "/api/home", "", nil), http.StatusOK).Body, lead) {
		t.Fatal("home leaked walled lead")
	}
}

func TestReviewEventsCleanup(t *testing.T) {
	k := installed(t)
	k.firm()
	send := k.sendForm("", k.Open, k.ClientContact)
	up := k.want(k.do(coretest.Staff, "POST", "/api/sends/"+send+"/uploads", k.Open, &form{fields: map[string]string{"question_id": "papers"}, fileName: "sample.pdf", data: []byte("%PDF-1.4\n%%EOF\n")}), http.StatusCreated)
	k.Staff.Must(http.StatusOK, "POST", "/api/v1/files/"+k.str(up, "file_id")+"/trash", map[string]any{})
	k.DeliverEvents()
	if k.moduleCount(`SELECT count(*) FROM uploads WHERE id=$1`, k.str(up, "id")) != 0 {
		t.Fatalf("file.trashed left local row; received=%s", k.moduleString(`SELECT coalesce(string_agg(payload_json, '|'), '') FROM received_events`))
	}
	k.closeMatter(k.Open)
	k.DeliverEvents()
	if k.moduleString(`SELECT state FROM form_sends WHERE id=$1`, send) != "closed" {
		t.Fatal("matter.closed left an open send")
	}
	k.want(k.saveAnswer(coretest.Staff, send, k.Open, "situation", "Refused after closure"), http.StatusConflict)
}

func TestReviewPhonePartialFailureResumes(t *testing.T) {
	k := newKit(t)
	k.Install(k.signed)
	k.want(k.decide("payments:write"), http.StatusOK)
	k.firm()
	k.setFee()
	in := phoneIn{email: k.email("partial"), phone: k.phone(), method: "check", key: "partial-synthetic"}
	in.date, in.clock = k.bookable(false)
	beforeM, beforeP := k.matters(), k.payments()
	first := k.postPhone(coretest.Staff, in)
	if first.Code < 400 || k.matters() != beforeM+1 || k.payments() != beforeP {
		t.Fatalf("partial failure: %d %s", first.Code, first.Body)
	}
	k.reapprove()
	retry := k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
	if k.matters() != beforeM+1 || k.payments() != beforeP+1 || k.str(retry, "matter_id") == "" {
		t.Fatal("retry did not resume the original matter")
	}
}

func TestReviewSeedConcurrentFirstRequests(t *testing.T) {
	k := installed(t)
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	tok := k.ctx(coretest.Admin, "")
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); statuses <- k.doTok(k.Admin, tok, "GET", "/api/forms", nil).Code }()
	}
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("concurrent first form request %d", status)
		}
	}
	if k.moduleCount(`SELECT count(*) FROM forms WHERE slug='general-intake'`) != 1 {
		t.Fatal("seed duplicated")
	}
}

// No direct source is queried for wall details: the result is only a slot list.
func TestReviewBusyAcrossWalls(t *testing.T) {
	k := installed(t)
	k.firm()
	pick := k.slots(false)[0]
	end := mustTime(pick.Start).Add(30 * time.Minute)
	k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"matter_id": k.Walled, "title": "Walled sample meeting", "kind": "client_meeting", "starts_at": pick.Start, "ends_at": end.Format(time.RFC3339)})
	r := k.want(k.do(coretest.Staff, "GET", "/api/slots", "", nil), http.StatusOK)
	if strings.Contains(r.Body, k.Walled) || strings.Contains(r.Body, "Walled sample meeting") {
		t.Fatal("slot list disclosed wall details")
	}
	var listed struct {
		Slots []struct {
			Start string `json:"starts_at"`
		} `json:"slots"`
	}
	k.decode(r, &listed)
	for _, sl := range listed.Slots {
		if sl.Start == pick.Start {
			t.Fatal("walled busy slot offered")
		}
	}
}

func TestReviewPhoneBusyBeforeAnyWrite(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	date, clock := k.bookable(false)
	loc := chicago()
	start, err := time.ParseInLocation("2006-01-02 15:04", date+" "+clock, loc)
	if err != nil {
		t.Fatal(err)
	}
	k.Staff.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic busy consult", "kind": "block", "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)})
	beforeC, beforeM, beforeP := k.Count(`SELECT count(*) FROM core.contacts`), k.matters(), k.payments()
	r := k.postPhone(coretest.Staff, phoneIn{email: k.email("busy"), phone: k.phone(), method: "check", date: date, clock: clock})
	if r.Code != http.StatusConflict || k.code(r) != "slot_unavailable" {
		t.Fatalf("busy phone call %d %s", r.Code, r.Body)
	}
	if k.Count(`SELECT count(*) FROM core.contacts`) != beforeC || k.matters() != beforeM || k.payments() != beforeP {
		t.Fatal("busy slot wrote caller, matter or payment")
	}
}

// Keep the ordinary browser regression above enabled. This header-authenticated
// session write separately checks exact form-body replay through the core proxy.
func TestReviewFormBodyReplayWithSessionCSRF(t *testing.T) {
	k := installed(t)
	send := k.sendForm("", k.Open, k.ClientContact)
	page := k.want(k.do(coretest.ClientRole, "GET", "/client/questionnaire?matter_id="+k.Open, k.Open, nil), http.StatusOK)
	marker := `hx-post="`
	i := strings.Index(page.Body, marker)
	if i < 0 {
		t.Fatal("no rendered autosave action")
	}
	path := html.UnescapeString(strings.SplitN(page.Body[i+len(marker):], `"`, 2)[0])
	body := url.Values{"context": {html.UnescapeString(hiddenValue(page.Body, "context"))}, "__present": {"situation"}, "situation": {"Repeated keys and decoded + values survive."}}
	req, err := http.NewRequest(http.MethodPost, k.URL+path, strings.NewReader(body.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// Use the module-scoped token from the authenticated frame GET.
	req.Header.Set("X-CSRF-Token", html.UnescapeString(hiddenValue(page.Body, "csrf")))
	res, err := k.Client.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("authorized form replay: %d", res.StatusCode)
	}
	if got := k.answer(coretest.ClientRole, send, k.Open, "situation"); got != body.Get("situation") {
		t.Fatalf("body replay: %s", got)
	}
}

func TestReviewBusyAssignedAcrossWalls(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	pick := k.slots(false)[0]
	k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"matter_id": k.Walled, "title": "Walled assigned sample", "kind": "client_meeting", "starts_at": pick.Start, "ends_at": mustTime(pick.Start).Add(30 * time.Minute).Format(time.RFC3339), "attendee_user_ids": []string{k.Attorney.ID}})
	for _, query := range []string{"", "?attorney_user_id=" + k.Attorney.ID} {
		r := k.want(k.do(coretest.Staff, "GET", "/api/slots"+query, "", nil), http.StatusOK)
		if strings.Contains(r.Body, k.Walled) || strings.Contains(r.Body, "Walled assigned sample") || strings.Contains(r.Body, pick.Start) {
			t.Fatalf("assigned wall occupancy: %s", r.Body)
		}
	}
	p := k.public("SyntheticAssignedBusy/2026")
	p.start()
	r := k.want(p.do(http.MethodGet, "/p/intake/api/public/slots?step_token="+url.QueryEscape(p.tok), nil), http.StatusOK)
	if strings.Contains(r.Body, pick.Start) || strings.Contains(r.Body, k.Walled) {
		t.Fatal("public slots ignored assigned walled occupancy")
	}
}

func TestReviewTrashEventWallVisibility(t *testing.T) {
	k := installed(t)
	send := k.sendForm("", k.Open, k.ClientContact)
	up := k.want(k.do(coretest.Staff, "POST", "/api/sends/"+send+"/uploads", k.Open, &form{fields: map[string]string{"question_id": "papers"}, fileName: "sample.pdf", data: []byte("%PDF-1.4\n%%EOF\n")}), http.StatusCreated)
	k.Wall(k.Open, k.Attorney)
	k.Attorney.Must(http.StatusOK, "POST", "/api/v1/files/"+k.str(up, "file_id")+"/trash", map[string]any{})
	k.DeliverEvents()
	if k.moduleCount(`SELECT count(*) FROM received_events WHERE action='file.trashed' AND record_id=$1`, k.str(up, "file_id")) != 0 {
		t.Fatal("file.trashed disclosed a walled file to the module service")
	}
	if k.moduleCount(`SELECT count(*) FROM uploads WHERE id=$1`, k.str(up, "id")) != 1 {
		t.Fatal("an undeliverable wall event changed the local upload")
	}
}
