package acceptance

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

type pass5RoundTrip func(*http.Request) (*http.Response, error)

func (f pass5RoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type pass5BeforeWrite struct {
	path   string
	fail   atomic.Bool
	writes atomic.Int32
}

func (f *pass5BeforeWrite) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	if r.Method == http.MethodPost && r.URL.Path == f.path {
		f.writes.Add(1)
		if f.fail.Load() {
			return nil, errors.New("synthetic write never reached core")
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestFixPass5StaffChangedInput(t *testing.T) {
	for _, field := range []string{"email", "notes", "portal email"} {
		t.Run(field, func(t *testing.T) {
			k := newKit(t)
			fault := &pass5BeforeWrite{path: "/api/v1/events"}
			if field == "email" {
				fault.path = "/api/v1/contact-emails"
			}
			if field == "notes" {
				fault.path = "/api/v1/notes"
			}
			if field == "portal email" {
				fault.path = "/api/v1/client-access"
			}
			fault.fail.Store(true)
			k.coreHTTP = &http.Client{Transport: fault}
			k.Install(k.signed)
			k.ApproveAll("intake")
			k.firm()
			k.setFee()
			in := phoneIn{key: "synthetic-pass5-" + field, email: k.email("original"), phone: k.phone(), notes: "Original synthetic call note", method: "check"}
			body := k.phoneBody(in)
			first := k.do(coretest.Staff, "POST", "/api/phone-intake", "", body)
			if field == "portal email" {
				k.want(first, http.StatusCreated)
			} else {
				k.want(first, http.StatusBadGateway)
			}
			before := fault.writes.Load()
			fault.fail.Store(false)
			if field == "notes" {
				body["call_notes"] = "Corrected synthetic call note"
			} else {
				body["email"] = k.email("corrected")
			}
			conflict := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
			if k.code(conflict) != "idempotency_conflict" || !strings.Contains(conflict.Body, "Restore the original details") {
				t.Fatalf("unclear conflict: %s", conflict.Body)
			}
			if fault.writes.Load() != before {
				t.Fatal("changed request reached core")
			}
			// The form error shows the same explanation to staff.
			form := url.Values{"_return": {"/start"}, "method": {"check"}}
			for key, value := range body {
				if _, nested := value.(map[string]any); !nested {
					form.Set(key, fmt.Sprint(value))
				}
			}
			page := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", form), http.StatusConflict)
			if !strings.Contains(page.Body, "Restore the original details") || !strings.Contains(page.Body, "<html") {
				t.Fatalf("staff form hid conflict: %s", page.Body)
			}
			delete(body, "_return")
			body["email"] = in.email
			body["call_notes"] = in.notes
			k.wantOne(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusOK, http.StatusCreated)
		})
	}
}

func TestFixPass5OpeningAfterDecline(t *testing.T) {
	for _, channel := range []string{"phone", "public"} {
		t.Run(channel, func(t *testing.T) {
			now := time.Now().In(chicago())
			now = time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 0, 0, chicago())
			k, p, lead, _, ctl, _ := reviewFixCardOnKit(t, newKitAt(t, now))
			key := "public:" + lead
			var body map[string]any
			pay := func(token string) coretest.Resp {
				return p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token))
			}
			if channel == "phone" {
				key = "synthetic-pass5-decline"
				body = k.phoneBody(phoneIn{key: key, email: k.email("decline"), phone: k.phone(), method: "card"})
				delete(body, "date")
				delete(body, "time")
				delete(body, "format")
				pay = func(token string) (resp coretest.Resp) {
					body["payment"].(map[string]any)["token"] = token
					k.whileRunning(func() { resp = k.do(coretest.Staff, "POST", "/api/phone-intake", "", body) })
					return resp
				}
			}
			ctl.processor.DeclineNext("card_declined")
			k.want(pay(fakeCardToken(t)), http.StatusPaymentRequired)
			if k.moduleCount(`SELECT count(*) FROM continuation_openings WHERE workflow_key=$1`, key) != 0 {
				t.Fatal("decline fixed the opening date")
			}
			elapsed := 2 * time.Minute
			if channel == "phone" {
				elapsed = 48 * time.Hour
			}
			*k.clock = now.Add(elapsed)
			if channel == "public" {
				k.publicBook(p, lead)
			}
			paid := k.want(pay(fakeCardToken(t)), http.StatusCreated)
			matter := k.str(paid, "matter_id")
			got := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil)
			expected := k.clock.In(chicago()).Format(time.DateOnly)
			if got.JSON["opened_on"] != expected || ctl.processor.Charges() != 1 {
				t.Fatalf("opening after decline: %s want %s charges=%d", got.Body, expected, ctl.processor.Charges())
			}
			k.want(pay(""), http.StatusOK)
			if ctl.processor.Charges() != 1 {
				t.Fatal("replay charged again")
			}
		})
	}
}

func TestFixPass5ExistingLeadOpeningBackfill(t *testing.T) {
	k, p, lead, _, ctl, transport := reviewFixCard(t)
	transport.failContact.Store(true)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
	old := time.Date(2026, 11, 21, 2, 0, 0, 0, time.UTC)
	db := k.ModuleDB("intake")
	for _, q := range []string{`DELETE FROM continuation_births WHERE workflow_key=$1`, `DELETE FROM continuation_openings WHERE workflow_key=$1`, `DELETE FROM continuation_decisions WHERE workflow_key=$1`, `DELETE FROM retry_workflows WHERE workflow_key=$1`} {
		if _, err := db.Exec(q, "public:"+lead); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE leads SET created_at=$2 WHERE id=$1`, lead, old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE card_intents SET created_at=$2 WHERE workflow_key=$1`, "public:"+lead, old.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	transport.failContact.Store(false)
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
	matter := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+k.str(paid, "matter_id"), nil)
	if matter.JSON["opened_on"] != "2026-11-20" || ctl.processor.Charges() != 1 {
		t.Fatalf("legacy opening: %s charges=%d", matter.Body, ctl.processor.Charges())
	}
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusOK)
}

func TestFixPass5LeadScopeDeniedAndLocalFailure(t *testing.T) {
	k := newKit(t)
	var denied atomic.Bool
	transport := pass5RoundTrip(func(r *http.Request) (*http.Response, error) {
		if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
			return nil, errors.New("synthetic transport requires localhost")
		}
		if denied.Load() && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/calendar-events/") {
			return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"scope_denied","detail":"Synthetic permission denied"}`)), Request: r}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	k.coreHTTP = &http.Client{Transport: transport}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	lead, book := fixPass3Booking(t, k, "public")
	k.want(book(), http.StatusCreated)
	denied.Store(true)
	for _, path := range []string{"/api/leads/" + lead, "/lead?lead=" + lead} {
		resp := k.want(k.do(coretest.Staff, "GET", path, "", nil), http.StatusOK)
		if !strings.Contains(resp.Body, "permission to read the calendar") || strings.Contains(resp.Body, "Try again later") {
			t.Fatalf("permanent denial: %s", resp.Body)
		}
	}
	denied.Store(false)
	db := k.ModuleDB("intake")
	if _, err := db.Exec(`ALTER TABLE calendar_link_choices RENAME TO unavailable_calendar_choices`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`ALTER TABLE unavailable_calendar_choices RENAME TO calendar_link_choices`)
	for _, path := range []string{"/api/leads/" + lead, "/lead?lead=" + lead} {
		k.want(k.do(coretest.Staff, "GET", path, "", nil), http.StatusBadGateway)
	}
}
