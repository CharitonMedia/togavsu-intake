package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Observe requests at the real core boundary. Faults never contact an outside host.
type portalTransportP5 struct {
	t            *testing.T
	calls        atomic.Int64
	before       func(string)
	after        func(string)
	unavailable  atomic.Bool
	lost         atomic.Bool
	currentStep  atomic.Value
	stepOverride string
}

func (f *portalTransportP5) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("local core only")
	}
	if r.Method != "POST" || r.URL.Path != "/api/v1/client-access" {
		return http.DefaultTransport.RoundTrip(r)
	}
	f.calls.Add(1)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var body map[string]string
	if err := json.Unmarshal(raw, &body); err != nil {
		f.t.Error(err)
	}
	if len(body) != 1 || body["contact_id"] == "" || r.Header.Get(modulekit.PublicStepHeader) == "" || r.Header.Get("X-Togavsu-Context-Token") != "" {
		f.t.Error("public invitation must send only contact id through current public step")
	}
	if current, _ := f.currentStep.Load().(string); current != r.Header.Get(modulekit.PublicStepHeader) {
		f.t.Error("invitation reused an earlier public request step")
	}
	if f.unavailable.CompareAndSwap(true, false) {
		return nil, errors.New("synthetic core unavailable before invitation")
	}
	if f.before != nil {
		f.before(body["contact_id"])
	}
	if f.stepOverride != "" {
		r = r.Clone(r.Context())
		r.Header = r.Header.Clone()
		r.Header.Set(modulekit.PublicStepHeader, f.stepOverride)
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && f.after != nil {
		f.after(body["contact_id"])
	}
	if err == nil && f.lost.CompareAndSwap(true, false) {
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, errors.New("synthetic lost invitation response")
	}
	return res, err
}

func TestPass5PublicPortalInvitation(t *testing.T) {
	for _, scenario := range []string{"sent", "skipped", "failed", "existing account", "missing email", "scope not approved", "operation not listed", "wrong workflow", "unavailable", "lost response"} {
		t.Run(scenario, func(t *testing.T) {
			k := newKit(t)
			tr := &portalTransportP5{t: t}
			k.coreHTTP = &http.Client{Transport: tr}
			k.publicRequestStep = func(step string) { tr.currentStep.Store(step) }
			if scenario == "operation not listed" {
				files := shipped(t)
				files["togavsu-module.yaml"] = bytes.ReplaceAll(files["togavsu-module.yaml"], []byte("  - grantClientAccess\n"), nil)
				signed, _, err := modulekit.BuildInstallable(k.priv, files)
				if err != nil {
					t.Fatal(err)
				}
				k.signed = signed
			}
			k.Install(k.signed)
			if scenario == "scope not approved" {
				k.want(k.decide("client_access:write"), 200)
			} else {
				k.ApproveAll("intake")
			}
			k.firm()
			k.enablePublic()
			k.LawPay.Configure()
			k.coreFees(true, 16300, 42700)
			if scenario == "unavailable" {
				tr.unavailable.Store(true)
			}
			if scenario == "lost response" {
				tr.lost.Store(true)
			}
			tr.before = func(contact string) {
				switch scenario {
				case "existing account":
					k.Admin.Must(200, "POST", "/api/v1/client-access", map[string]string{"contact_id": contact})
				case "missing email":
					res := k.Admin.Must(200, "GET", "/api/v1/contact-emails?contact_id="+contact, nil)
					var rows struct {
						Data []struct {
							ID string `json:"id"`
						} `json:"data"`
					}
					if err := json.Unmarshal([]byte(res.Body), &rows); err != nil {
						t.Fatal(err)
					}
					if len(rows.Data) != 1 {
						t.Fatal("missing email fixture", res.Body)
					}
					page := k.Admin.Must(200, "GET", "/practice/contacts/"+contact+"?tab=info", nil)
					remove := publicFormP2(t, page.Body, "/practice/contacts/"+contact+"/emails/"+rows.Data[0].ID+"/remove")
					k.Admin.Must(303, "POST", remove.action, remove.values)
				case "skipped":
					k.Admin.Must(200, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]string{"value": ""})
				case "failed":
					k.Mail.SetReject(true)
				}
			}
			tr.after = func(contact string) {
				if scenario == "failed" {
					k.Mail.SetReject(false)
				}
				if scenario == "skipped" {
					k.Admin.Must(200, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]string{"value": "127.0.0.1"})
				}
				if scenario == "missing email" {
					k.Admin.Must(201, "POST", "/api/v1/contact-emails", map[string]any{"contact_id": contact, "email": k.email("restored"), "primary": true, "label": "Home"})
				}
			}
			if scenario == "wrong workflow" {
				other := k.public("different-workflow")
				k.want(other.browser("GET", "/p/intake/start", nil), 200)
				tr.stepOverride, _ = tr.currentStep.Load().(string)
			}
			p, lead, f := startPublicP4(k, "telephone")
			page := k.want(p.browser("POST", "", &f), 200)
			f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
			f.set(t, "payment_token", fakeCardToken(t))
			k.want(p.browser("POST", "", &f), 200)
			status := k.moduleString(`SELECT portal_status FROM lead_portal_access WHERE lead_id=$1`, lead)
			want := "created"
			switch scenario {
			case "existing account":
				want = "conflict"
			case "missing email":
				want = "validation"
			case "scope not approved", "operation not listed":
				want = "scope_denied"
			case "wrong workflow":
				want = "not_found"
			case "unavailable", "lost response":
				want = "core_unavailable"
			}
			if status != want {
				t.Fatalf("portal status %s, want %s", status, want)
			}
			mail := k.moduleString(`SELECT mail_status FROM lead_portal_delivery WHERE lead_id=$1`, lead)
			if want == "created" && mail != scenario {
				t.Fatalf("mail status %s, want %s", mail, scenario)
			}
			if want == "created" && scenario != "sent" && !strings.Contains(k.moduleString(`SELECT portal_reason FROM lead_portal_access WHERE lead_id=$1`, lead), "Reset the password") {
				t.Fatal("mail failure lacks reset instruction")
			}
			notices := k.Count(`SELECT count(*) FROM core.notifications WHERE kind='intake.followup' AND (title LIKE 'Portal%' OR title LIKE 'Core could%' OR title LIKE 'No usable%' OR title LIKE 'An account%')`)
			if (scenario == "sent" && notices != 0) || (scenario != "sent" && notices != 1) {
				t.Fatal("portal staff notices", notices)
			}
			// Restore only local mail, leaving the saved invitation result unchanged.
			k.Mail.SetReject(false)
			k.Admin.Must(200, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]string{"value": "127.0.0.1"})
			tr.before = nil
			tr.after = nil

			k.want(p.browser("POST", "", &f), 200)
			calls := int64(1)
			if scenario == "unavailable" || scenario == "lost response" {
				calls = 2
				want = "created"
				if scenario == "lost response" {
					want = "conflict"
				}
				if got := k.moduleString(`SELECT portal_status FROM lead_portal_access WHERE lead_id=$1`, lead); got != want {
					t.Fatal(got, want)
				}
			}
			k.want(p.browser("POST", "", &f), 200)
			if tr.calls.Load() != calls {
				t.Fatal("invitation repeated after saved outcome", tr.calls.Load(), calls)
			}
			contact := k.moduleString(`SELECT contact_id FROM leads WHERE id=$1`, lead)
			account := k.Admin.Do("GET", "/api/v1/client-access?contact_id="+contact, nil)
			if want == "created" || want == "conflict" {
				k.want(account, 200)
				if k.str(account, "user_id") == "" || account.JSON["must_change_password"] != true {
					t.Fatal("portal account missing or does not require password change")
				}
			} else {
				k.want(account, 404)
			}

			mails := confirmationMailsP4(k)
			if len(mails) != 1 {
				t.Fatal("one confirmation required", len(mails))
			}
			hasLink := strings.Contains(mails[0], "/portal/intake/questionnaire?")
			// An already sent confirmation is immutable, including after outage recovery.
			linkExpected := scenario == "sent" || scenario == "skipped" || scenario == "failed" || scenario == "existing account"
			if hasLink != linkExpected {
				t.Fatal("wrong portal link", mails[0])
			}
			if scenario == "sent" && !strings.Contains(mails[0], "sign-in details arrive in a separate email from the firm") {
				t.Fatal(mails[0])
			}
			if scenario == "skipped" || scenario == "failed" {
				if strings.Contains(mails[0], "sign-in details arrive") || !strings.Contains(mails[0], "We'll help you sign in to our client portal.") {
					t.Fatal(mails[0])
				}
			}
			for _, msg := range mails {
				if strings.Contains(msg, "Temporary password:") {
					t.Fatal("intake sent credentials")
				}
			}
			page = k.want(k.do(coretest.Staff, "GET", "/lead?lead="+lead, "", nil), 200)
			if !strings.Contains(page.Body, "Portal") {
				t.Fatal(page.Body)
			}
			if k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 || len(k.LawPay.Charges()) != 1 {
				t.Fatal("portal retry repeated booking or payment")
			}
		})
	}
}
