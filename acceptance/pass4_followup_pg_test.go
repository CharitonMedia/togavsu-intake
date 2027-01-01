package acceptance

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Start at the real public page, selecting only rendered controls throughout.
func startPublicP4(k *kit, format string) (*pub, string, staffBrowserForm) {
	k.t.Helper()
	p := k.public("pass4-browser")
	page := k.want(p.browser("GET", "/p/intake/start", nil), 200)
	f := publicFormP2(k.t, page.Body, "/p/intake/triage")
	page = k.want(p.browser("GET", f.action+"?"+f.values.Encode(), nil), 200)
	f = publicFormP2(k.t, page.Body, "/p/intake/api/public/lead")
	choices := publicAreaChoicesP3(page.Body)
	area := ""
	for id := range choices {
		area = id
		break
	}
	for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("pass4"), "phone": k.phone(), "practice_area_id": area, "situation": "A sample family law question.", "track": "something_else", "consent": "true", "street_address": "100 Sample Street", "city": "Testville", "region": "MO", "postal_code": "65000", "referral_source": "Referral", "others": "Riley Placeholder", "other_party_date_of_birth": "1990-02-03"} {
		f.set(k.t, name, value)
	}
	page = k.want(p.browser("POST", "", &f), 200)
	p.tok = stepToken(page.Body)
	p.moduleCSRF = hiddenValue(page.Body, "module_csrf")
	lead := hiddenValue(page.Body, "lead_id")
	if format != "in_person" {
		f = publicFormP2(k.t, page.Body, "/p/intake/booking")
		f.set(k.t, "format", format)
		page = k.want(p.browser("GET", f.action+"?"+f.values.Encode(), nil), 200)
	}
	return p, lead, publicFormP2(k.t, page.Body, "/p/intake/api/public/book")
}
func confirmationMailsP4(k *kit) []string {
	k.t.Helper()
	var out []string
	for _, m := range k.Mail.Messages() {
		msg, err := mail.ReadMessage(strings.NewReader(m.Data))
		if err != nil {
			k.t.Fatal(err)
		}
		var body io.Reader = msg.Body
		if msg.Header.Get("Content-Transfer-Encoding") == "quoted-printable" {
			body = quotedprintable.NewReader(body)
		}
		raw, err := io.ReadAll(body)
		if err != nil {
			k.t.Fatal(err)
		}
		subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
		if err != nil {
			k.t.Fatal(err)
		}
		text := subject + "\n" + string(raw)
		if strings.Contains(subject, "Consultation Confirmed") {
			out = append(out, text)
		}
	}
	return out
}

// When the core can't save the address, the booking still finishes: the address stays on
// the lead, the outcome is not_made, and staff are alerted.
func TestPass4PublicAddressFailureKeepsTheBooking(t *testing.T) {
	k, _ := switchKitP2(t)
	allow := k.RefuseInserts("practice_records", "NEW.kind = 'address'")
	defer allow()
	p, lead, f := startPublicP4(k, "in_person")
	page := k.want(p.browser("POST", "", &f), 200)
	p.tok = stepToken(page.Body)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	f.set(t, "payment_token", fakeCardToken(t))
	k.want(p.browser("POST", "", &f), 200)
	if status := k.moduleString(`SELECT address_status FROM lead_contact_details WHERE lead_id=$1`, lead); status != "not_made" {
		t.Fatalf("address_status = %s, want not_made", status)
	}
	if !strings.Contains(k.moduleString(`SELECT payload_json FROM leads WHERE id=$1`, lead), "100 Sample Street") {
		t.Fatal("the lead lost the street address")
	}
	contact := k.moduleString(`SELECT contact_id FROM leads WHERE id=$1`, lead)
	if address := k.Admin.Must(200, "GET", "/api/v1/contact-addresses?contact_id="+contact, nil); strings.Contains(address.Body, "100 Sample Street") {
		t.Fatal("the refused address is on the contact", address.Body)
	}
	if k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE 'Street address saved%'`) != 1 {
		t.Fatal("staff were not alerted once about the address")
	}
	if k.moduleString(`SELECT matter_id FROM leads WHERE id=$1`, lead) == "" || k.Count(`SELECT count(*) FROM core.calendar_events`) != 1 {
		t.Fatal("the booking did not finish")
	}
}

func TestPass4PublicDetailsPortalAndConfirmation(t *testing.T) {
	k, _ := switchKitP2(t)
	p, lead, f := startPublicP4(k, "in_person")
	page := k.want(p.browser("POST", "", &f), 200)
	p.tok = stepToken(page.Body)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	f.set(t, "payment_token", fakeCardToken(t))
	k.want(p.browser("POST", "", &f), 200)
	k.want(p.browser("POST", "", &f), 200)
	if k.moduleString(`SELECT portal_status FROM lead_portal_access WHERE lead_id=$1`, lead) != "created" || k.moduleString(`SELECT mail_status FROM lead_portal_delivery WHERE lead_id=$1`, lead) != "sent" {
		t.Fatal("new public contact did not receive invitation")
	}
	if k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE 'Portal account%'`) != 0 {
		t.Fatal("successful portal invitation raised an alert")
	}
	contact := k.moduleString(`SELECT contact_id FROM leads WHERE id=$1`, lead)
	address := k.Admin.Must(200, "GET", "/api/v1/contact-addresses?contact_id="+contact, nil)
	// The core saves the visitor's address on the contact. The payment step was sent
	// twice above, and there is still one address.
	var saved struct {
		Data []struct {
			Line1      string `json:"line1"`
			City       string `json:"city"`
			Region     string `json:"region"`
			PostalCode string `json:"postal_code"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(address.Body), &saved); err != nil {
		t.Fatal(err)
	}
	if status := k.moduleString(`SELECT address_status FROM lead_contact_details WHERE lead_id=$1`, lead); status != "made" {
		t.Fatalf("address_status = %s, want made: %s", status, k.logs.String())
	}
	if len(saved.Data) != 1 || saved.Data[0].Line1 != "100 Sample Street" || saved.Data[0].City != "Testville" || saved.Data[0].Region != "MO" || saved.Data[0].PostalCode != "65000" {
		t.Fatalf("the contact's addresses: %s", address.Body)
	}
	if k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE 'Street address saved%'`) != 0 || strings.Contains(k.logs.String(), "public contact address not saved") {
		t.Fatal("a saved address raised an alert", k.logs.String())
	}
	matter := k.moduleString(`SELECT matter_id FROM leads WHERE id=$1`, lead)
	notes := k.Admin.Must(200, "GET", "/api/v1/notes?matter_id="+matter, nil)
	if !strings.Contains(notes.Body, "Referral") {
		t.Fatal("referral was not recorded", notes.Body)
	}
	if !strings.Contains(k.moduleString(`SELECT conflict_hits_json FROM leads WHERE id=$1`, lead), "Riley Placeholder") {
		t.Fatal("browser other-party name was dropped")
	}
	registry := k.Admin.Must(200, "GET", "/api/v1/conflict-records?q=Placeholder", nil)
	var conflicts struct {
		Data []struct {
			Name     string  `json:"name"`
			MatterID *string `json:"matter_id"`
			DOB      *string `json:"date_of_birth"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(registry.Body), &conflicts); err != nil {
		t.Fatal(err)
	}
	otherDOB := false
	for _, person := range conflicts.Data {
		if person.Name == "Riley Placeholder" && person.MatterID != nil && *person.MatterID == matter && person.DOB != nil && *person.DOB == "1990-02-03" {
			otherDOB = true
		}
	}
	if !otherDOB {
		t.Fatal("other-party date was not sent to core", registry.Body)
	}
	callerRegistry := k.Admin.Must(200, "GET", "/api/v1/conflict-records?q=Avery", nil)
	conflicts.Data = nil
	if err := json.Unmarshal([]byte(callerRegistry.Body), &conflicts); err != nil {
		t.Fatal(err)
	}
	callerFound := false
	for _, person := range conflicts.Data {
		if person.Name == "Avery Sample" && person.MatterID != nil && *person.MatterID == matter {
			callerFound = true
			if person.DOB != nil && *person.DOB != "" {
				t.Fatal("other party's date was assigned to the caller", callerRegistry.Body)
			}
		}
	}
	if !callerFound {
		t.Fatal("caller conflict record missing", callerRegistry.Body)
	}

	page = k.want(k.do(coretest.Staff, "GET", "/lead?lead="+lead, "", nil), 200)
	for _, v := range []string{"100 Sample Street", "65000", "Referral", "1990-02-03", "Portal account created.", "Invitation email: sent.", "Confirmation email sent."} {
		if !strings.Contains(page.Body, v) {
			t.Fatal(v, page.Body)
		}
	}
	mails := confirmationMailsP4(k)
	if len(mails) != 1 || !strings.Contains(mails[0], "Hi Avery,") {
		t.Fatal(mails)
	}
	var at time.Time
	if err := k.ModuleDB("intake").QueryRow(`SELECT starts_at FROM bookings WHERE lead_id=$1`, lead).Scan(&at); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"Example Law LLC", at.In(chicago()).Format("Monday, January 2, 2006 at 3:04 PM MST"), "America/Chicago", "in person", "100 Main St, Testville, MO 65000", "$163.00"} {
		if !strings.Contains(mails[0], v) {
			t.Fatal(v, mails[0])
		}
	}
	if !strings.Contains(mails[0], "/portal/") || !strings.Contains(mails[0], "sign-in details arrive in a separate email from the firm") {
		t.Fatal("public mail omitted portal instructions", mails[0])
	}
}
func TestPass4PublicOptionalScopes(t *testing.T) {
	k := newKit(t)
	k.Install(k.signed)
	k.want(k.decide("notifications:write", "mail:send"), 200)
	k.firm()
	k.enablePublic()
	k.coreFees(true, "", 42700)
	p, lead, f := startPublicP4(k, "telephone")
	page := k.want(p.browser("POST", "", &f), 200)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	page = k.want(p.browser("POST", "", &f), 200)
	if !strings.Contains(page.Body, "on our calendar") || k.moduleString(`SELECT step_reached FROM leads WHERE id=$1`, lead) != "booked" {
		t.Fatal(page.Body)
	}
	if k.moduleString(`SELECT fee_status FROM leads WHERE id=$1`, lead) != "fee due" || k.moduleString(`SELECT status FROM booking_confirmations`) != "not_sent" {
		t.Fatal("outcomes not recorded")
	}
	page = k.want(k.do(coretest.Staff, "GET", "/lead?lead="+lead, "", nil), 200)
	if !strings.Contains(page.Body, "Confirmation email not sent.") || !strings.Contains(page.Body, "mail permission") {
		t.Fatal(page.Body)
	}
	if len(confirmationMailsP4(k)) != 0 || !strings.Contains(k.logs.String(), "notification failed") {
		t.Fatal("optional failure not logged")
	}
}
func TestPass4StaffConfirmation(t *testing.T) {
	for _, scenario := range []string{"paid", "no charge", "mail refused", "mail failed"} {
		t.Run(scenario, func(t *testing.T) {
			k := newKit(t)
			k.Install(k.signed)
			if scenario == "mail refused" {
				k.want(k.decide("mail:send"), 200)
			} else {
				k.ApproveAll("intake")
			}
			k.firm()
			k.LawPay.Configure()
			k.coreFees(true, 16300, 42700)
			method := "check"
			if scenario == "no charge" {
				method = "waived"
			}
			f := k.newStaffForm(method)
			date, clock := k.bookable(false)
			f.set(t, "appointment_choice", "book")
			f.set(t, "date", date)
			f.set(t, "time", clock)
			f.set(t, "format", "telephone")
			if scenario == "mail failed" {
				k.Mail.SetReject(true)
			}
			page := k.want(k.submitStaffForm(f), 200)
			k.want(k.submitStaffForm(f), 200)
			if !strings.Contains(page.Body, "Intake call saved") {
				t.Fatal(page.Body)
			}
			status := k.moduleString(`SELECT status FROM booking_confirmations`)
			if strings.HasPrefix(scenario, "mail ") {
				if status != "not_sent" || len(confirmationMailsP4(k)) != 0 || k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE 'Consultation confirmation not sent.%'`) == 0 {
					t.Fatal(status)
				}
			} else {
				mails := confirmationMailsP4(k)
				if status != "sent" || len(mails) != 1 {
					t.Fatal(status, mails)
				}
				paid := "$163.00"
				if scenario == "no charge" {
					paid = "no charge"
				}
				for _, v := range []string{"Example Law LLC", "we look forward to meeting you", "telephone", "We'll call you.", paid, "/portal/intake/questionnaire?matter_id="} {
					if !strings.Contains(mails[0], v) {
						t.Fatal(v, mails[0])
					}
				}
			}
		})
	}
}

type finishFailureP4 struct{ armed atomic.Bool }

func (f *finishFailureP4) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("local core only")
	}
	if strings.HasSuffix(r.URL.Path, "/conflict-checks") && r.Method == http.MethodPost && f.armed.CompareAndSwap(true, false) {
		return nil, errors.New("synthetic finish failure")
	}
	return http.DefaultTransport.RoundTrip(r)
}
func TestPass4FeesOffFinishRetry(t *testing.T) {
	tr := &finishFailureP4{}
	k := newKit(t)
	k.coreHTTP = &http.Client{Transport: tr}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	k.coreFees(false, 16300, 42700)
	p, lead, f := startPublicP4(k, "telephone")
	tr.armed.Store(true)
	page := k.want(p.browser("POST", "", &f), 502)
	if k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 {
		t.Fatal("finish did not fail after booking")
	}
	link := ""
	for _, m := range staffLinkPatternP4.FindAllStringSubmatch(page.Body, -1) {
		if strings.Contains(m[1], "/p/intake/payment?") {
			link = m[1]
			break
		}
	}
	if link == "" {
		t.Fatal("no working finish link", page.Body)
	}
	page = k.want(p.browser("GET", strings.ReplaceAll(link, "&amp;", "&"), nil), 200)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	page = k.want(p.browser("POST", "", &f), 200)
	if !strings.Contains(page.Body, "No charge was made.") || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 || k.payments() != 0 {
		t.Fatal(page.Body)
	}
}
func TestPass4SettingsAndActiveStaffAreas(t *testing.T) {
	k := installed(t)
	k.firm()
	k.coreFees(true, 16300, 42700)
	inactive := k.Admin.Must(201, "POST", "/api/v1/practice-areas", map[string]any{"name": "Inactive sample area", "active": false})
	id := k.str(inactive, "id")
	// A past call keeps its area name after the directory entry is retired.
	f := k.newStaffForm("waived")
	f.set(t, "practice_area_id", id)
	k.want(k.submitStaffForm(f), 200)
	k.Admin.Must(200, "PATCH", "/api/v1/practice-areas/"+id, map[string]any{"active": false})
	page := k.want(k.do(coretest.Staff, "GET", "/phone-intake", "", nil), 200)
	if strings.Contains(page.Body, id) || strings.Contains(page.Body, "Inactive sample area") {
		t.Fatal(page.Body)
	}
	home := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), 200)
	if !strings.Contains(home.Body, "Inactive sample area") {
		t.Fatal("historical area name was lost")
	}
	for _, enabled := range []bool{true, false} {
		k.coreFees(enabled, 19100, 42900)
		page = k.want(k.do(coretest.Staff, "GET", "/settings", "", nil), 200)
		state := "off"
		if enabled {
			state = "on"
		}
		for _, v := range []string{"Consultation charging: " + state, "$191.00", "$429.00", "Admin &gt; Payments"} {
			if !strings.Contains(page.Body, v) {
				t.Fatal(v, page.Body)
			}
		}
		res := k.want(k.do(coretest.Staff, "GET", "/api/settings/status", "", nil), 200)
		var status struct {
			Fees struct {
				Enabled   bool `json:"enabled"`
				Standard  int  `json:"standard_cents"`
				Emergency int  `json:"emergency_cents"`
			} `json:"consult_fees"`
		}
		if err := json.Unmarshal([]byte(res.Body), &status); err != nil {
			t.Fatal(err)
		}
		if status.Fees.Enabled != enabled || status.Fees.Standard != 19100 || status.Fees.Emergency != 42900 {
			t.Fatal(res.Body)
		}
	}
}

var staffLinkPatternP4 = regexp.MustCompile(`<a[^>]+href="([^"]+)"`)

type loseConfirmationP4 struct{ armed atomic.Bool }

func (f *loseConfirmationP4) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("local core only")
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && r.URL.Path == "/api/v1/mail/messages" && f.armed.CompareAndSwap(true, false) {
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, errors.New("synthetic lost mail response")
	}
	return res, err
}
func TestPass4ConfirmationLostResponse(t *testing.T) {
	k := newKit(t)
	tr := &loseConfirmationP4{}
	k.coreHTTP = &http.Client{Transport: tr}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	p, lead, f := startPublicP4(k, "telephone")
	page := k.want(p.browser("POST", "", &f), 200)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	f.set(t, "payment_token", fakeCardToken(t))
	tr.armed.Store(true)
	k.want(p.browser("POST", "", &f), 200)
	if len(confirmationMailsP4(k)) != 1 || k.moduleString(`SELECT status FROM booking_confirmations`) != "not_sent" {
		t.Fatal("lost response was not recorded")
	}
	k.Admin.Must(200, "PATCH", "/api/v1/settings/firm.name", map[string]any{"value": "Example Law LLC (Testcounty)"})
	k.want(p.browser("POST", "", &f), 200)
	if len(confirmationMailsP4(k)) != 1 || k.moduleString(`SELECT status FROM booking_confirmations`) != "sent" || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 || len(k.LawPay.Charges()) != 1 {
		t.Fatal("confirmation recovery repeated a send, charge or booking")
	}
}
