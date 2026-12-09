package acceptance

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestStaffFix1DeclineRetry(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	for _, mode := range []string{"cash", "corrected email"} {
		t.Run(mode, func(t *testing.T) {
			ctl.processor.DeclineNext("card_declined")
			f := k.newStaffForm("card")
			f.set(t, "payment_token", fakeCardToken(t))
			f.set(t, "referral_source", "Other")
			f.set(t, "referral_other", "Sample referral")
			f.set(t, "emergency", "true")
			f.values["others"] = []string{"Riley Placeholder", "Jordan Testwell"}
			before, payments, charges := k.matters(), k.payments(), ctl.processor.Charges()
			declined := k.want(k.submitStaffForm(f), http.StatusPaymentRequired)
			retry := k.staffForm(declined.Body)
			if retry.values.Get("idempotency_key") == "" || retry.values.Get("idempotency_key") == f.values.Get("idempotency_key") {
				t.Fatal("decline did not supply a fresh key")
			}
			for name, values := range f.values {
				if name == "idempotency_key" || name == "payment_token" {
					continue
				}
				if strings.Join(retry.values[name], "|") != strings.Join(values, "|") {
					t.Fatalf("decline lost %s", name)
				}
			}
			if k.matters() != before || k.payments() != payments || ctl.processor.Charges() != charges {
				t.Fatal("decline created a matter, payment or charge")
			}
			if mode == "cash" {
				retry.set(t, "method", "cash")
			} else {
				retry.set(t, "email", k.email("corrected"))
				retry.set(t, "payment_token", fakeCardToken(t))
			}
			var completed coretest.Resp
			k.whileRunning(func() { completed = k.submitStaffForm(retry) })
			k.want(completed, http.StatusOK)
			k.want(k.submitStaffForm(retry), http.StatusOK)
			wantCharges := charges
			if mode != "cash" {
				wantCharges++
			}
			if k.matters() != before+1 || k.payments() != payments+1 || ctl.processor.Charges() != wantCharges {
				t.Fatal("retry did not finish exactly once")
			}
			id := k.staffCallID(retry)
			matter := k.moduleString(`SELECT matter_id FROM intake_calls WHERE id=$1`, id)
			contact := k.moduleString(`SELECT contact_id FROM intake_calls WHERE id=$1`, id)
			emails := k.Admin.Must(http.StatusOK, "GET", "/api/v1/contact-emails?contact_id="+contact, nil)
			if !strings.Contains(emails.Body, retry.values.Get("email")) {
				t.Fatalf("corrected email was not saved: %s", emails.Body)
			}
			if k.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1`, matter) != 1 {
				t.Fatal("retry has duplicate payments")
			}
			if k.moduleCount(`SELECT count(*) FROM intake_calls WHERE idempotency_key=$1 AND matter_id IS NULL AND payment_decline_json<>''`, f.values.Get("idempotency_key")) != 1 {
				t.Fatal("original decline was changed")
			}
		})
	}
}

type staffFix1Fault struct{ losePatch atomic.Bool }

func (f *staffFix1Fault) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/matters/") && resp.StatusCode == http.StatusOK && f.losePatch.CompareAndSwap(true, false) {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return nil, errors.New("synthetic lost matter patch response")
	}
	return resp, err
}

func TestStaffFix1MatterOwnership(t *testing.T) {
	fault := &staffFix1Fault{}
	k := newKit(t)
	k.coreHTTP = &http.Client{Transport: fault}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.setFee()
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	for _, mode := range []string{"attach", "new", "resume new"} {
		t.Run(mode, func(t *testing.T) {
			f := k.newStaffForm("pro_bono")
			var attached string
			if mode == "attach" {
				c := k.person("Avery", "Sample", f.values.Get("email"), f.values.Get("phone"))
				attached = k.openMatter("Sample v. Placeholder", c, k.PracticeArea)
				k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/matters/"+attached, map[string]any{"responsible_attorney_user_id": k.Admin.ID, "billing_type": "flat", "situation_brief": "Original situation."})
			}
			slots := k.want(k.do(coretest.Staff, "GET", "/api/slots?format=video", "", nil), http.StatusOK).JSON["slots"].([]any)
			slot := slots[0].(map[string]any)
			for name, value := range map[string]string{"format": "video", "appointment_choice": "book", "date": slot["date"].(string), "time": slot["time"].(string)} {
				f.set(t, name, value)
			}
			before := k.matters()
			if attached != "" {
				guard := k.want(k.submitStaffForm(f), http.StatusConflict)
				f = k.staffForm(guard.Body)
				f.choose(t, "attach_matter_id", attached)
			}
			if mode == "resume new" {
				fault.losePatch.Store(true)
				failed := k.want(k.submitStaffForm(f), http.StatusBadGateway)
				f = k.staffForm(failed.Body)
				if fault.losePatch.Load() {
					t.Fatal("did not exercise lost PATCH response")
				}
			}
			k.want(k.submitStaffForm(f), http.StatusOK)
			k.want(k.submitStaffForm(f), http.StatusOK)
			matter := k.moduleString(`SELECT matter_id FROM intake_calls WHERE id=$1`, k.staffCallID(f))
			m := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil)
			if attached != "" {
				if matter != attached || k.matters() != before || m.JSON["billing_type"] != "flat" || m.JSON["responsible_attorney_user_id"] != k.Admin.ID || m.JSON["situation_brief"] != "Original situation." {
					t.Fatalf("attached matter changed: %s", m.Body)
				}
				if k.moduleCount(`SELECT count(*) FROM retry_requests WHERE idempotency_key=$1`, f.values.Get("idempotency_key")+":matter-intake") != 0 {
					t.Fatal("attached call sent a matter PATCH")
				}
			} else if k.matters() != before+1 || m.JSON["billing_type"] != "pro_bono" || m.JSON["responsible_attorney_user_id"] != k.Attorney.ID {
				t.Fatalf("new matter lost intake choices: %s", m.Body)
			}
		})
	}
}

func TestStaffFix1PhoneAndBilling(t *testing.T) {
	k := installed(t)
	k.firm()
	for _, tc := range []struct{ name, raw, country, want, billing string }{
		{"local", "660-555-0123", "1", "+16605550123", "hourly"},
		{"explicit US", "+16605550124", "44", "+16605550124", "flat"},
		{"US calling code without plus", "16605550125", "1", "+16605550125", "hourly"},
		{"international", "+442079460123", "1", "+442079460123", "flat"},
		{"configured country", "2079460124", "44", "+442079460124", "hourly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k.setSetting("default_country_calling_code", tc.country)
			k.setSetting("default_billing_types_json", `{}`)
			if tc.billing == "flat" {
				k.setSetting("default_billing_types_json", `{"`+k.PracticeArea+`":"flat"}`)
			}
			f := k.newStaffForm("waived")
			f.set(t, "phone", tc.raw)
			k.want(k.submitStaffForm(f), http.StatusOK)
			id := k.staffCallID(f)
			contact := k.moduleString(`SELECT contact_id FROM intake_calls WHERE id=$1`, id)
			matter := k.moduleString(`SELECT matter_id FROM intake_calls WHERE id=$1`, id)
			phones := k.Admin.Must(http.StatusOK, "GET", "/api/v1/contact-phones?contact_id="+contact, nil)
			var doc struct {
				Data []struct {
					E164 string `json:"e164"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(phones.Body), &doc); err != nil {
				t.Fatal(err)
			}
			if len(doc.Data) != 1 || doc.Data[0].E164 != tc.want {
				t.Fatalf("wrong saved calling code: %s", phones.Body)
			}
			m := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil)
			if m.JSON["billing_type"] != tc.billing {
				t.Fatalf("wrong billing default: %s", m.Body)
			}
		})
	}
	k.setSetting("default_country_calling_code", "1")
	k.setSetting("default_billing_types_json", `{"`+k.PracticeArea+`":"contingency"}`)
	f := k.newStaffForm("waived")
	invalid := k.want(k.submitStaffForm(f), http.StatusUnprocessableEntity)
	if !strings.Contains(invalid.Body, "Set each default billing type to hourly or flat") {
		t.Fatalf("missing billing instruction: %s", invalid.Body)
	}
}

func TestStaffFix1FormMessages(t *testing.T) {
	k := installed(t)
	k.firm()
	f := k.newStaffForm("waived")
	page := k.want(k.do(coretest.Staff, "GET", "/phone-intake", "", nil), http.StatusOK)
	if strings.Contains(page.Body, "Video appointments need") || !strings.Contains(page.Body, `data-prefix="/m/intake"`) {
		t.Fatal("wrong initial video warning or missing module prefix")
	}
	for _, format := range []string{"in_person", "telephone", "video"} {
		f.set(t, "format", format)
		f.set(t, "first_name", "")
		bad := k.want(k.submitStaffForm(f), http.StatusUnprocessableEntity)
		if strings.Contains(bad.Body, "Video appointments need") != (format == "video") || !strings.Contains(bad.Body, "Enter the caller&#39;s first name, last name, email and phone.") {
			t.Fatalf("wrong warning or caller error for %s: %s", format, bad.Body)
		}
	}
	f.set(t, "first_name", "Avery")
	f.set(t, "phone", "bad")
	bad := k.want(k.submitStaffForm(f), http.StatusUnprocessableEntity)
	if !strings.Contains(bad.Body, "Enter the phone number with area code, like 660-555-0123.") {
		t.Fatal("missing phone instruction")
	}
	f.set(t, "phone", k.phone())
	k.setSetting("situation_length", "12")
	bad = k.want(k.submitStaffForm(f), http.StatusUnprocessableEntity)
	if !strings.Contains(bad.Body, "Shorten the situation to 12 characters.") {
		t.Fatal("missing situation instruction")
	}
}

// Count directory and detail requests, including their ids, to catch an
// accidental return to scanning the firm's entire matter/contact directories.
type staffFix1Reads struct {
	mu    sync.Mutex
	paths []string
}

func (c *staffFix1Reads) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	if r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/api/v1/matters") || strings.HasPrefix(r.URL.Path, "/api/v1/contacts")) {
		c.mu.Lock()
		c.paths = append(c.paths, r.URL.Path)
		c.mu.Unlock()
	}
	return http.DefaultTransport.RoundTrip(r)
}
func (c *staffFix1Reads) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	paths := c.paths
	c.paths = nil
	return paths
}

func TestStaffFix1HomeLabels(t *testing.T) {
	reads := &staffFix1Reads{}
	k := newKit(t)
	k.coreHTTP = &http.Client{Transport: reads}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	for i := 0; i < 4; i++ {
		c := k.person("Avery", "Sample", k.email("unrelated"), "")
		k.openMatter("Sample v. Placeholder", c, k.PracticeArea)
	}
	var last staffBrowserForm
	formID := k.createForm()
	for i := 0; i < 3; i++ {
		last = k.newStaffForm("waived")
		k.want(k.submitStaffForm(last), http.StatusOK)
		call := k.staffCallID(last)
		matter := k.moduleString(`SELECT matter_id FROM intake_calls WHERE id=$1`, call)
		contact := k.moduleString(`SELECT contact_id FROM intake_calls WHERE id=$1`, call)
		send := k.sendForm(formID, matter, contact)
		if _, err := k.ModuleDB("intake").Exec(`UPDATE form_sends SET state='submitted',submitted_at=clock_timestamp() WHERE id=$1`, send); err != nil {
			t.Fatal(err)
		}
		answer := "synthetic-preview-answer-" + send
		if _, err := k.ModuleDB("intake").Exec(`INSERT INTO answers(id,send_id,question_id,state,created_at,updated_at) VALUES ($1,$2,'what_happened','answered',clock_timestamp(),clock_timestamp())`, answer, send); err != nil {
			t.Fatal(err)
		}
		if _, err := k.ModuleDB("intake").Exec(`INSERT INTO answer_edits(id,answer_id,old_value_json,new_value_json,editor_role,created_at) VALUES ($1,$2,'null','"Synthetic flag for staff."','flag',clock_timestamp())`, "synthetic-preview-edit-"+send, answer); err != nil {
			t.Fatal(err)
		}
	}
	id := k.staffCallID(last)
	matter := k.moduleString(`SELECT matter_id FROM intake_calls WHERE id=$1`, id)
	contact := k.moduleString(`SELECT contact_id FROM intake_calls WHERE id=$1`, id)
	k.setSetting("intake_list_page_size", "1")
	reads.take()
	page := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
	paths := reads.take()
	if len(paths) != 4 {
		t.Fatalf("home exceeded current-page reads: %v", paths)
	}
	for _, path := range paths {
		if path != "/api/v1/matters/"+matter && path != "/api/v1/contacts/"+contact {
			t.Fatalf("home read unrelated record: %s", path)
		}
	}
	if !strings.Contains(page.Body, "Avery Sample") || !strings.Contains(page.Body, "Older calls and leads") || !strings.Contains(page.Body, "General firm intake") || !strings.Contains(page.Body, "Synthetic flag for staff.") {
		t.Fatal("home lost labels or pagination")
	}
	// Both questionnaire sections retain the forms lane's labels and answer
	// links while sharing the staff lane's bounded preview and visibility cache.
	home := k.want(k.do(coretest.Staff, "GET", "/api/home", "", nil), http.StatusOK)
	for _, section := range []string{"submitted", "flags"} {
		items := home.JSON[section].([]any)
		if len(items) != 1 {
			t.Fatalf("%s preview has %d rows, want 1", section, len(items))
		}
		item := items[0].(map[string]any)
		send, _ := item["id"].(string)
		if section == "flags" {
			send = item["send_id"].(string)
		}
		if item["client_name"] != "Avery Sample" || item["form_name"] != "General firm intake" || item["date"] == "" || !strings.Contains(item["url"].(string), "/matter/answers/"+send+"?") {
			t.Fatalf("%s lost questionnaire labels or answer link: %v", section, item)
		}
		if !strings.Contains(page.Body, "/matter/answers/"+send+"?") {
			t.Fatalf("%s has no rendered answer link", section)
		}
	}
	k.Wall(matter, k.Attorney)
	hidden := k.want(k.do(coretest.Staff, "GET", "/api/home", "", nil), http.StatusOK)
	if strings.Contains(hidden.Body, id) || strings.Contains(hidden.Body, "Synthetic flag for staff.") || hidden.JSON["next_cursor"] == "" {
		t.Fatal("hidden row leaked or stopped pagination")
	}
	p := k.public("SyntheticStatus/1.0")
	k.enablePublic()
	p.start()
	lead := k.wantOne(p.lead(k.email("lead"), k.phone(), "Riley", "Placeholder"), http.StatusOK, http.StatusCreated)
	leadID := k.str(lead, "lead_id")
	for step, label := range map[string]string{"lead": "Caller details saved", "booking": "Choosing an appointment", "processing": "Payment in progress", "booked": "Appointment booked", "paid": "Consultation paid"} {
		if _, err := k.ModuleDB("intake").Exec(`UPDATE leads SET step_reached=$2 WHERE id=$1`, leadID, step); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/home", "/lead?lead=" + leadID} {
			got := k.want(k.do(coretest.Staff, "GET", path, "", nil), http.StatusOK)
			if !strings.Contains(got.Body, label) || strings.Contains(got.Body, ">"+step+"<") || strings.Contains(got.Body, "status: "+step+"<") {
				t.Fatalf("wrong staff status %s: %s", step, got.Body)
			}
		}
	}
}
