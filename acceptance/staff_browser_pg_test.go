package acceptance

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Parse successful HTML controls, including selects, checked radios, textareas
// and repeated names. Tests change only controls carried by the rendered form.
type staffBrowserForm struct {
	action   string
	values   url.Values
	controls map[string]bool
	buttons  map[string][]string
}

var staffAttrs = regexp.MustCompile(`([a-zA-Z_-]+)(?:="([^"]*)")?`)

func staffAttributes(raw string) map[string]string {
	out := map[string]string{}
	for _, a := range staffAttrs.FindAllStringSubmatch(raw, -1) {
		out[a[1]] = html.UnescapeString(a[2])
	}
	return out
}
func staffForms(body string) []staffBrowserForm {
	out := []staffBrowserForm{}
	for _, f := range regexp.MustCompile(`(?s)<form\b([^>]*)>(.*?)</form>`).FindAllStringSubmatch(body, -1) {
		a := staffAttributes(f[1])
		form := staffBrowserForm{action: a["action"], values: url.Values{}, controls: map[string]bool{}, buttons: map[string][]string{}}
		for _, m := range regexp.MustCompile(`<input\b([^>]*)>`).FindAllStringSubmatch(f[2], -1) {
			a := staffAttributes(m[1])
			name := a["name"]
			if name == "" {
				continue
			}
			form.controls[name] = true
			if _, disabled := a["disabled"]; disabled {
				continue
			}
			if a["type"] == "checkbox" || a["type"] == "radio" {
				if _, checked := a["checked"]; !checked {
					continue
				}
			}
			form.values.Add(name, a["value"])
		}
		for _, m := range regexp.MustCompile(`(?s)<textarea\b([^>]*)>(.*?)</textarea>`).FindAllStringSubmatch(f[2], -1) {
			a := staffAttributes(m[1])
			if a["name"] != "" {
				form.controls[a["name"]] = true
				form.values.Add(a["name"], html.UnescapeString(m[2]))
			}
		}
		for _, m := range regexp.MustCompile(`(?s)<select\b([^>]*)>(.*?)</select>`).FindAllStringSubmatch(f[2], -1) {
			a := staffAttributes(m[1])
			name := a["name"]
			if name == "" {
				continue
			}
			form.controls[name] = true
			value := ""
			for i, opt := range regexp.MustCompile(`(?s)<option\b([^>]*)>(.*?)</option>`).FindAllStringSubmatch(m[2], -1) {
				attrs := staffAttributes(opt[1])
				if i == 0 {
					value = attrs["value"]
				}
				if _, selected := attrs["selected"]; selected {
					value = attrs["value"]
					break
				}
			}
			form.values.Add(name, value)
		}
		for _, m := range regexp.MustCompile(`(?s)<button\b([^>]*)>`).FindAllStringSubmatch(f[2], -1) {
			a := staffAttributes(m[1])
			if a["name"] != "" {
				form.buttons[a["name"]] = append(form.buttons[a["name"]], a["value"])
			}
		}
		out = append(out, form)
	}
	return out
}
func (f *staffBrowserForm) set(t *testing.T, name, value string) {
	t.Helper()
	if !f.controls[name] {
		t.Fatalf("form has no %s control", name)
	}
	f.values.Set(name, value)
}
func (f *staffBrowserForm) choose(t *testing.T, name, value string) {
	t.Helper()
	for _, v := range f.buttons[name] {
		if v == value {
			f.values.Set(name, value)
			return
		}
	}
	t.Fatalf("form has no %s=%s button", name, value)
}
func (k *kit) staffForm(body string) staffBrowserForm {
	k.t.Helper()
	for _, f := range staffForms(body) {
		if f.values.Get("idempotency_key") != "" {
			return f
		}
	}
	k.t.Fatalf("phone form missing: %s", body)
	return staffBrowserForm{}
}
func (k *kit) newStaffForm(method string) staffBrowserForm {
	k.t.Helper()
	page := k.want(k.do(coretest.Staff, "GET", "/phone-intake", "", nil), http.StatusOK)
	f := k.staffForm(page.Body)
	for _, name := range []string{"context", "csrf", "idempotency_key"} {
		if f.values.Get(name) == "" {
			k.t.Fatalf("missing %s in rendered form", name)
		}
	}
	for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("browser"), "phone": k.phone(), "practice_area_id": k.PracticeArea, "referral_source": "Referral", "situation": "Sample contract question.", "notes": "Called for a consultation.", "method": method} {
		f.set(k.t, name, value)
	}
	return f
}
func (k *kit) submitStaffForm(f staffBrowserForm) coretest.Resp {
	k.t.Helper()
	req, err := http.NewRequest(http.MethodPost, k.URL+f.action, strings.NewReader(f.values.Encode()))
	if err != nil {
		k.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// A real cookie form must pass core's frame CSRF check. No helper supplies
	// headers or a new idempotency key for this request.
	client := *k.Staff.HTTP
	client.CheckRedirect = nil
	resp, err := client.Do(req)
	if err != nil {
		k.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		k.t.Fatal(err)
	}
	return coretest.Resp{Code: resp.StatusCode, Body: string(body)}
}
func (k *kit) staffCallID(f staffBrowserForm) string {
	return k.moduleString(`SELECT id FROM intake_calls WHERE idempotency_key=$1`, f.values.Get("idempotency_key"))
}

func TestStaffRenderedPhoneForm(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	for _, method := range []string{"check", "waived", "pro_bono"} {
		t.Run(method, func(t *testing.T) {
			f := k.newStaffForm(method)
			before := k.matters()
			pays := k.payments()
			page := k.want(k.submitStaffForm(f), http.StatusOK)
			if !strings.Contains(page.Body, "Intake call saved") || !strings.Contains(page.Body, "Avery Sample") || !strings.Contains(page.Body, "Take another call") {
				t.Fatalf("missing confirmation: %s", page.Body)
			}
			id := k.staffCallID(f)
			matter := k.moduleString(`SELECT matter_id FROM intake_calls WHERE id=$1`, id)
			if k.matters() != before+1 {
				t.Fatal("form did not create exactly one matter")
			}
			got := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil)
			if got.JSON["situation_brief"] != f.values.Get("situation") {
				t.Fatalf("situation missing on matter: %s", got.Body)
			}
			if method == "pro_bono" && got.JSON["billing_type"] != "pro_bono" {
				t.Fatalf("pro bono missing: %s", got.Body)
			}
			notes := k.Admin.Must(http.StatusOK, "GET", "/api/v1/notes?matter_id="+matter, nil).Body
			for _, want := range []string{f.values.Get("situation"), f.values.Get("notes"), "Referral"} {
				if !strings.Contains(notes, want) {
					t.Fatalf("missing note %q: %s", want, notes)
				}
			}
			if method == "waived" && !strings.Contains(notes, "Consult fee: Waived") {
				t.Fatal("consultation waiver missing from matter note")
			}
			if k.Count(`SELECT count(*) FROM core.events WHERE action='intake.call_taken' AND matter_id=$1`, matter) != 1 {
				t.Fatal("call wrote duplicate timeline events")
			}
			var conflicts struct {
				Hits []map[string]any `json:"hits"`
			}
			if err := json.Unmarshal([]byte(k.moduleString(`SELECT conflict_hits_json FROM intake_calls WHERE id=$1`, id)), &conflicts); err != nil {
				t.Fatal(err)
			}
			for _, hit := range conflicts.Hits {
				if hit["matched_record_type"] == "conflict_record" && k.Count(`SELECT count(*) FROM core.conflict_records WHERE id=$1 AND matter_id=$2`, hit["matched_id"], matter) != 0 {
					t.Fatal("fresh call reported its own conflict record")
				}
			}

			if method == "check" {
				if k.payments() != pays+1 || !strings.Contains(page.Body, "Check recorded") {
					t.Fatal("check was not recorded")
				}
			} else {
				if k.payments() != pays || !strings.Contains(page.Body, "Portal account not made yet") || !strings.Contains(page.Body, "Make it now") {
					t.Fatal("unbooked/unpaid call made a portal account")
				}
			}
			k.want(k.submitStaffForm(f), http.StatusOK)
			if k.matters() != before+1 {
				t.Fatal("browser retry made a duplicate matter")
			}
			if method == "waived" {
				forms := staffForms(page.Body)
				if len(forms) != 1 {
					t.Fatalf("missing make portal form: %s", page.Body)
				}
				portal := k.want(k.submitStaffForm(forms[0]), http.StatusOK)
				if !strings.Contains(portal.Body, "Portal account made.") {
					t.Fatalf("portal action did not return a confirmation: %s", portal.Body)
				}
			}
		})
	}
}

func TestStaffRenderedDuplicateChoices(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	t.Run("ambiguous picker reuses contact", func(t *testing.T) {
		f := k.newStaffForm("waived")
		email := f.values.Get("email")
		a := k.person("Avery", "Sample", email, "")
		k.person("Avery", "Sample", email, "")
		before := k.matters()
		guard := k.want(k.submitStaffForm(f), http.StatusConflict)
		if !strings.Contains(guard.Body, "Use this person") || !strings.Contains(guard.Body, "New person") || k.matters() != before {
			t.Fatalf("missing guard: %s", guard.Body)
		}
		picked := k.staffForm(guard.Body)
		if picked.values.Encode() != f.values.Encode() {
			t.Fatalf("guard lost fields: before=%v after=%v", f.values, picked.values)
		}
		picked.choose(t, "contact_id", a)
		k.want(k.submitStaffForm(picked), http.StatusOK)
		if got := k.moduleString(`SELECT contact_id FROM intake_calls WHERE id=$1`, k.staffCallID(picked)); got != a {
			t.Fatal("picker did not reuse selected contact")
		}
	})
	t.Run("shared phone different name offers new person", func(t *testing.T) {
		f := k.newStaffForm("pro_bono")
		other := k.person("Riley", "Placeholder", k.email("riley"), f.values.Get("phone"))
		before := k.matters()
		guard := k.want(k.submitStaffForm(f), http.StatusConflict)
		if !strings.Contains(guard.Body, "Riley Placeholder") {
			t.Fatalf("missing named candidate: %s", guard.Body)
		}
		picked := k.staffForm(guard.Body)
		picked.choose(t, "new_contact", "true")
		k.want(k.submitStaffForm(picked), http.StatusOK)
		if k.matters() != before+1 || k.moduleString(`SELECT contact_id FROM intake_calls WHERE id=$1`, k.staffCallID(picked)) == other {
			t.Fatal("shared phone reused a different person")
		}
	})
	for _, mode := range []string{"attach", "new"} {
		t.Run("existing matter "+mode, func(t *testing.T) {
			f := k.newStaffForm("waived")
			c := k.person("Avery", "Sample", f.values.Get("email"), f.values.Get("phone"))
			m := k.openMatter("Sample v. Placeholder", c, k.PracticeArea)
			before := k.matters()
			guard := k.want(k.submitStaffForm(f), http.StatusConflict)
			if !strings.Contains(guard.Body, "Sample v. Placeholder") || !strings.Contains(guard.Body, "Open a new matter anyway") {
				t.Fatalf("missing matter guard: %s", guard.Body)
			}
			picked := k.staffForm(guard.Body)
			if mode == "attach" {
				picked.choose(t, "attach_matter_id", m)
			} else {
				picked.choose(t, "force_matter", "true")
			}
			k.want(k.submitStaffForm(picked), http.StatusOK)
			got := k.moduleString(`SELECT matter_id FROM intake_calls WHERE id=$1`, k.staffCallID(picked))
			if mode == "attach" && (got != m || k.matters() != before) {
				t.Fatal("attach created a new matter")
			}
			if mode == "new" && (got == m || k.matters() != before+1) {
				t.Fatal("force did not make a new matter")
			}
		})
	}
}

func TestStaffRenderedSlotBooking(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	f := k.newStaffForm("waived")
	slots := k.want(k.do(coretest.Staff, "GET", "/api/slots?format=video", "", nil), http.StatusOK)
	offered, _ := slots.JSON["slots"].([]any)
	if len(offered) == 0 {
		t.Fatal("no slots offered")
	}
	slot := offered[0].(map[string]any)
	for name, value := range map[string]string{"appointment_choice": "book", "format": "video", "date": slot["date"].(string), "time": slot["time"].(string)} {
		f.set(t, name, value)
	}
	page := k.want(k.submitStaffForm(f), http.StatusOK)
	id := k.staffCallID(f)
	event := k.moduleString(`SELECT calendar_event_id FROM intake_calls WHERE id=$1`, id)
	matter := k.moduleString(`SELECT matter_id FROM intake_calls WHERE id=$1`, id)
	if event == "" || !strings.Contains(page.Body, "CST") && !strings.Contains(page.Body, "CDT") {
		t.Fatalf("booking missing firm-zone result: %s", page.Body)
	}
	m := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil)
	if m.JSON["responsible_attorney_user_id"] != k.Attorney.ID {
		t.Fatalf("booked attorney missing: %s", m.Body)
	}
	if !strings.Contains(page.Body, "Portal account made.") {
		t.Fatalf("booked call missing portal: %s", page.Body)
	}
}

func TestStaffRenderedCardDecline(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	ctl.processor.DeclineNext("card_declined")
	f := k.newStaffForm("card")
	f.set(t, "payment_token", fakeCardToken(t))
	before := k.matters()
	guard := k.want(k.submitStaffForm(f), http.StatusPaymentRequired)
	if !strings.Contains(guard.Body, "The card was declined.") || k.matters() != before {
		t.Fatalf("decline wrote matter or lost form: %s", guard.Body)
	}
	retry := k.staffForm(guard.Body)
	if retry.values.Get("notes") != f.values.Get("notes") || retry.values.Get("idempotency_key") == f.values.Get("idempotency_key") {
		t.Fatal("decline lost caller fields or retained the bound key")
	}
	if k.moduleCount(`SELECT count(*) FROM intake_calls WHERE payment_decline_json<>''`) != 1 {
		t.Fatal("decline record missing")
	}
	detail := k.want(k.do(coretest.Staff, "GET", "/api/phone-intake/"+k.staffCallID(f), "", nil), http.StatusOK)
	doc := k.moduleDoc()
	operation := doc["paths"].(map[string]any)["/api/phone-intake/{id}"].(map[string]any)["get"].(map[string]any)
	schema := operation["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	states := schema["properties"].(map[string]any)["portal_status"].(map[string]any)["enum"].([]any)
	admitted := false
	for _, state := range states {
		if state == detail.JSON["portal_status"] {
			admitted = true
		}
	}
	if !admitted {
		t.Fatalf("declined call's portal status is rejected by the served schema: %s", detail.Body)
	}

}

type staffCoreReads struct{ details atomic.Int64 }

func (c *staffCoreReads) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/api/v1/matters/") || strings.HasPrefix(r.URL.Path, "/api/v1/contacts/")) {
		c.details.Add(1)
	}
	return http.DefaultTransport.RoundTrip(r)
}
func TestStaffHomeAndLeadTab(t *testing.T) {
	reads := &staffCoreReads{}
	k := newKit(t)
	k.coreHTTP = &http.Client{Transport: reads}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.setFee()
	f := k.newStaffForm("waived")
	k.want(k.submitStaffForm(f), http.StatusOK)
	call := k.staffCallID(f)
	p := k.public("SyntheticStaffHome/1.0")
	k.enablePublic()
	p.start()
	lead := k.wantOne(p.lead(k.email("lead"), k.phone(), "Riley", "Placeholder"), http.StatusCreated, http.StatusOK)
	leadID := k.str(lead, "lead_id")
	reads.details.Store(0)
	page := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
	if reads.details.Load() != 2 {
		t.Fatal("home did not restrict core detail reads to the displayed call")
	}
	for _, want := range []string{"New intake call", "Avery Sample", "Riley Placeholder", "/phone-intake/" + call, "lead=" + leadID, "Referral", "Call saved"} {
		if !strings.Contains(page.Body, want) {
			t.Fatalf("home missing %q: %s", want, page.Body)
		}
	}
	tab := k.want(k.do(coretest.Staff, "GET", "/lead", "", nil), http.StatusOK)
	if !strings.Contains(tab.Body, "Calls and leads") {
		t.Fatal("empty lead tab did not show intake list")
	}
	detail := k.want(k.do(coretest.Staff, "GET", "/lead?lead="+leadID, "", nil), http.StatusOK)
	if !strings.Contains(detail.Body, "Riley Placeholder") || !strings.Contains(detail.Body, "Take this call") {
		t.Fatalf("lead tab missing caller: %s", detail.Body)
	}
	k.setSetting("intake_list_page_size", "1")
	first := k.want(k.do(coretest.Staff, "GET", "/api/home", "", nil), http.StatusOK)
	items, _ := first.JSON["leads"].([]any)
	cursor := k.str(first, "next_cursor")
	if len(items) != 1 || cursor == "" || items[0].(map[string]any)["id"] != leadID {
		t.Fatalf("first page was not newest: %s", first.Body)
	}
	second := k.want(k.do(coretest.Staff, "GET", "/api/home?cursor="+url.QueryEscape(cursor), "", nil), http.StatusOK)
	items, _ = second.JSON["leads"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != call || second.JSON["next_cursor"] != "" {
		t.Fatalf("second page lost call: %s", second.Body)
	}
	matter := k.moduleString(`SELECT matter_id FROM intake_calls WHERE id=$1`, call)
	k.Wall(matter, k.Attorney)
	hidden := k.want(k.do(coretest.Staff, "GET", "/api/home?cursor="+url.QueryEscape(cursor), "", nil), http.StatusOK)
	if strings.Contains(hidden.Body, call) {
		t.Fatal("home exposed a walled call")
	}
	k.want(k.do(coretest.Staff, "GET", "/api/home?cursor=bad", "", nil), http.StatusUnprocessableEntity)
}

func TestStaffRenderedBuiltinCardFields(t *testing.T) {
	k := installed(t)
	k.firm()
	fake := k.builtinLawPay()
	// Broken module fee JSON must not hide the core-priced built-in card fee.
	k.setSetting("consult_fees_json", "invalid synthetic JSON")
	f := k.newStaffForm("card")
	for name, value := range map[string]string{"billing_address": "100 Main St", "billing_zip": "65000", "exp_month": "12", "exp_year": "2027"} {
		f.set(t, name, value)
	}
	token := fakeCardToken(t)
	f.set(t, "payment_token", token)
	fake.mu.Lock()
	fake.decline[token] = true
	fake.mu.Unlock()
	before := k.matters()
	result := k.want(k.submitStaffForm(f), http.StatusPaymentRequired)
	again := k.staffForm(result.Body)
	if again.values.Get("idempotency_key") == f.values.Get("idempotency_key") {
		t.Fatal("decline retained the bound key")
	}
	for _, name := range []string{"billing_address", "billing_zip", "exp_month", "exp_year", "situation", "notes"} {
		if again.values.Get(name) != f.values.Get(name) {
			t.Fatalf("card guard lost %s", name)
		}
	}
	if k.matters() != before || fake.count() != 1 || fake.last()["amount"] != "17500" {
		t.Fatal("declined built-in card wrote a matter or used a browser/module fee")
	}
	if !strings.Contains(result.Body, `data-standard="17500"`) || !strings.Contains(result.Body, `id="card-number"`) {
		t.Fatalf("built-in secure fields or fee missing: %s", result.Body)
	}
}
