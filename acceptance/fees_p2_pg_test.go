package acceptance

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func (k *kit) coreFees(enabled bool, standard, emergency any) {
	k.t.Helper()
	for key, value := range map[string]any{"lawpay.consult_fee_enabled": enabled, "lawpay.consult_fee_cents": standard, "lawpay.emergency_fee_cents": emergency} {
		if value == "" {
			// Current admin validation refuses blanks. Seed only the legacy
			// stored state documented by CARD-CAPTURE.md, using the harness's
			// core-role fixture access. Runtime module code still uses the API.
			k.Admin.Must(http.StatusBadRequest, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": ""})
			// A non-default value guarantees a stored row for either fee.
			k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": 10100})
			if k.Count(`WITH saved AS (UPDATE core.settings SET value='' WHERE key=$1 RETURNING 1) SELECT count(*) FROM saved`, key) != 1 {
				k.t.Fatal("legacy blank fee fixture was not saved")
			}
			continue
		}
		k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": value})
	}
}

func TestPass2StaffFeesFromRenderedForms(t *testing.T) {
	k := installed(t)
	k.firm()
	k.LawPay.Configure()
	k.LawPay.Approve()
	const standard, emergency = 16300, 42700
	k.coreFees(true, standard, emergency)
	page := k.want(k.do(coretest.Staff, "GET", "/phone-intake", "", nil), 200)
	if !strings.Contains(page.Body, "Consultation fee: $163.00.") {
		t.Fatal("standard amount missing before JavaScript")
	}
	for _, method := range []string{"card", "check", "cash"} {
		for _, urgent := range []bool{false, true} {
			name := method + map[bool]string{false: " standard", true: " emergency"}[urgent]
			t.Run(name, func(t *testing.T) {
				beforeM, beforeP, beforeC := k.matters(), k.payments(), len(k.LawPay.Charges())
				f := k.newStaffForm(method)
				want := standard
				if urgent {
					f.set(t, "emergency", "true")
					want = emergency
				}
				if method == "card" && urgent {
					f.set(t, "first_name", "")
					rerender := k.want(k.submitStaffForm(f), 422)
					if !strings.Contains(rerender.Body, "Consultation fee: $427.00.") {
						t.Fatal("emergency amount missing before JavaScript")
					}
					f = k.staffForm(rerender.Body)
					f.set(t, "first_name", "Avery")
				}
				if method == "card" {
					f.set(t, "payment_token", fakeCardToken(t))
				}
				result := k.want(k.submitStaffForm(f), http.StatusOK)
				if !strings.Contains(result.Body, "Intake call saved") {
					t.Fatal(result.Body)
				}
				payment := k.moduleString(`SELECT payment_id FROM intake_calls WHERE idempotency_key=$1`, f.values.Get("idempotency_key"))
				matter := k.moduleString(`SELECT matter_id FROM intake_calls WHERE idempotency_key=$1`, f.values.Get("idempotency_key"))
				if k.matters() != beforeM+1 || k.payments() != beforeP+1 || k.Count(`SELECT count(*) FROM core.payments WHERE id=$1 AND matter_id=$2 AND amount_cents=$3 AND method=$4`, payment, matter, want, method) != 1 {
					t.Fatal("wrong matter payment amount or method")
				}
				if method == "card" && (len(k.LawPay.Charges()) != beforeC+1 || k.LawPay.Charges()[beforeC].Amount != jsonNumberP2(want)) {
					t.Fatal(k.LawPay.Charges())
				}
				k.want(k.submitStaffForm(f), http.StatusOK)
				if k.payments() != beforeP+1 || len(k.LawPay.Charges()) != beforeC+map[bool]int{true: 1, false: 0}[method == "card"] {
					t.Fatal("replay charged or recorded twice")
				}
			})
		}
	}
	t.Run("off", func(t *testing.T) {
		k.coreFees(false, standard, emergency)
		page := k.want(k.do(coretest.Staff, "GET", "/phone-intake", "", nil), 200)
		if !strings.Contains(page.Body, "Consultation fees are off. Turn them on in Admin &gt; Payments.") {
			t.Fatal(page.Body)
		}
		for _, m := range []string{"card", "check", "cash"} {
			if strings.Contains(page.Body, `name="method" value="`+m+`"`) {
				t.Fatal("offered a charge with fees off")
			}
		}
		beforeM, beforeP, beforeC := k.matters(), k.payments(), len(k.LawPay.Charges())
		f := k.newStaffForm("none")
		k.want(k.submitStaffForm(f), 200)
		if k.matters() != beforeM+1 || k.payments() != beforeP || len(k.LawPay.Charges()) != beforeC {
			t.Fatal("off intake did not save without a charge")
		}
	})
	for _, urgent := range []bool{false, true} {
		t.Run("unset"+map[bool]string{true: " emergency", false: " standard"}[urgent], func(t *testing.T) {
			if urgent {
				k.coreFees(true, standard, "")
			} else {
				k.coreFees(true, "", emergency)
			}
			beforeM, beforeC := k.matters(), len(k.LawPay.Charges())
			f := k.newStaffForm("card")
			f.set(t, "payment_token", fakeCardToken(t))
			if urgent {
				f.set(t, "emergency", "true")
			}
			r := k.want(k.submitStaffForm(f), 400)
			if !strings.Contains(r.Body, "Set the consultation fee in Admin &gt; Payments.") || k.matters() != beforeM || len(k.LawPay.Charges()) != beforeC {
				t.Fatal(r.Body)
			}
		})
	}
}

func jsonNumberP2(n int) string { b, _ := json.Marshal(n); return string(b) }

// Use only controls carried by the public page. The core and module CSRF tokens
// travel in the form; no request header or hand-built JSON supplies missing data.
func (p *pub) browser(method, path string, f *staffBrowserForm) coretest.Resp {
	p.k.t.Helper()
	var body io.Reader
	if f != nil {
		body = strings.NewReader(f.values.Encode())
		path = f.action
	}
	req, err := http.NewRequest(method, p.k.URL+path, body)
	if err != nil {
		p.k.t.Fatal(err)
	}
	req.Header.Set("User-Agent", p.ua)
	if f != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	client := *p.cl.HTTP
	client.CheckRedirect = nil
	res, err := client.Do(req)
	if err != nil {
		p.k.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		p.k.t.Fatal(err)
	}
	return coretest.Resp{Code: res.StatusCode, Body: string(raw), Loc: res.Request.URL.RequestURI()}
}
func publicFormP2(t *testing.T, body, action string) staffBrowserForm {
	t.Helper()
	for _, f := range staffForms(body) {
		if f.action == action {
			return f
		}
	}
	t.Fatalf("missing %s form: %s", action, body)
	return staffBrowserForm{}
}
func TestPass2PublicRenderedFlows(t *testing.T) {
	for _, mode := range []string{"standard", "emergency", "off"} {
		t.Run(mode, func(t *testing.T) {
			k := installed(t)
			k.firm()
			k.enablePublic()
			k.LawPay.Configure()
			k.coreFees(mode != "off", 16300, 42700)
			p := k.public("pass2-browser")
			page := k.want(p.browser("GET", "/p/intake/start", nil), 200)
			if mode == "off" && mentionsFeeP2(page.Body) {
				t.Fatal("off flow mentioned fees")
			}
			f := publicFormP2(t, page.Body, "/p/intake/triage")
			page = k.want(p.browser("GET", f.action+"?"+f.values.Encode(), nil), 200)
			f = publicFormP2(t, page.Body, "/p/intake/api/public/lead")
			choices := publicAreaChoicesP3(page.Body)
			if len(choices) == 0 || choices[k.PracticeArea] == "" {
				t.Fatalf("no named core practice-area choice: %v", choices)
			}
			selectedArea := ""
			for id := range choices {
				selectedArea = id
				break
			}
			for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("public-browser"), "phone": k.phone(), "practice_area_id": selectedArea, "situation": "A sample contract question.", "track": "something_else", "consent": "true"} {
				f.set(t, name, value)
			}
			if mode == "emergency" {
				f.set(t, "emergency", "true")
			}
			page = k.want(p.browser("POST", "", &f), 200)
			if k.moduleCount(`SELECT count(*) FROM leads WHERE practice_area_id=$1`, selectedArea) != 1 {
				t.Fatal("lead did not keep the selected core practice area")
			}
			f = publicFormP2(t, page.Body, "/p/intake/api/public/book")
			if f.values.Get("starts_at") == "" {
				t.Fatal("no rendered slot")
			}
			beforeP := k.payments()
			page = k.want(p.browser("POST", "", &f), 200)
			if mode != "off" {
				amount := "$163.00"
				if mode == "emergency" {
					amount = "$427.00"
				}
				if !strings.Contains(page.Body, "Consultation fee: "+amount) {
					t.Fatal(page.Body)
				}
				f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
				f.set(t, "payment_token", fakeCardToken(t))
				page = k.want(p.browser("POST", "", &f), 200)
				if len(k.LawPay.Charges()) != 1 || k.payments() != beforeP+1 {
					t.Fatal("paid flow has no matter receipt")
				}
				want := 16300
				if mode == "emergency" {
					want = 42700
				}
				if k.LawPay.Charges()[0].Amount != jsonNumberP2(want) {
					t.Fatal(k.LawPay.Charges())
				}
			} else if mentionsFeeP2(page.Body) || !strings.Contains(page.Loc, "/questionnaire") || len(k.LawPay.Charges()) != 0 || k.payments() != beforeP {
				t.Fatal(page.Body)
			}
			f = publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
			for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("questionnaire"), "phone": k.phone(), "situation": "Sample contract question.", "consent": "true"} {
				f.set(t, name, value)
			}
			page = k.want(p.browser("POST", "", &f), 200)
			if !strings.Contains(page.Body, "Your answers have been submitted.") {
				t.Fatal(page.Body)
			}
		})
	}
}

// Lose an approved response after the real core processed it. Both charge and
// attach retries must preserve one gateway call and one matter payment.
type lostLawPayResponse struct{ charge, attach atomic.Bool }

func (l *lostLawPayResponse) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("local core only")
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && res.StatusCode == 200 && (r.URL.Path == "/api/v1/operating/pay" && l.charge.CompareAndSwap(true, false) || strings.HasSuffix(r.URL.Path, "/attach") && l.attach.CompareAndSwap(true, false)) {
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, errors.New("synthetic lost receipt response")
	}
	return res, err
}
func TestPass2LostLawPayResponses(t *testing.T) {
	for _, phase := range []string{"charge", "attach"} {
		t.Run(phase, func(t *testing.T) {
			transport := &lostLawPayResponse{}
			k := newKit(t)
			k.coreHTTP = &http.Client{Transport: transport}
			k.Install(k.signed)
			k.ApproveAll("intake")
			k.firm()
			k.LawPay.Configure()
			k.coreFees(true, 16300, 42700)
			f := k.newStaffForm("card")
			f.set(t, "payment_token", fakeCardToken(t))
			if phase == "charge" {
				transport.charge.Store(true)
			} else {
				transport.attach.Store(true)
			}
			beforeP := k.payments()
			status := 502
			if phase == "attach" {
				status = 409
			}
			k.want(k.submitStaffForm(f), status)
			k.want(k.submitStaffForm(f), 200)
			if len(k.LawPay.Charges()) != 1 || k.payments() != beforeP+1 {
				t.Fatal("lost response duplicated payment")
			}
		})
	}
}

func TestPass2PublicSettingCheckbox(t *testing.T) {
	k := installed(t)
	for _, enabled := range []bool{true, false} {
		page := k.Admin.Must(200, "GET", "/admin?tab=modules", nil)
		if !strings.Contains(page.Body, `type="checkbox" id="ms-intake-public_flow_enabled"`) {
			t.Fatal("public flow setting is not a checkbox")
		}
		var f staffBrowserForm
		for _, form := range staffForms(page.Body) {
			if form.action == "/admin/modules/settings" && form.values.Get("module_id") == "intake" {
				f = form
				break
			}
		}
		if f.action == "" {
			t.Fatal("module settings form missing")
		}
		if enabled {
			f.set(t, "setting:public_flow_enabled", "true")
		} else {
			values := f.values["setting:public_flow_enabled"]
			f.values.Del("setting:public_flow_enabled")
			for _, value := range values {
				if value != "true" {
					f.values.Add("setting:public_flow_enabled", value)
				}
			}
			if f.values.Get("setting:public_flow_enabled") != "false" {
				t.Fatal("unchecked form is missing its rendered false control")
			}
		}
		browser := &pub{k: k, cl: k.Admin.Client, ua: "pass2-admin"}
		k.want(browser.browser("POST", "", &f), 200)
		settings := k.Admin.Must(200, "GET", "/api/v1/modules/intake/settings", nil)
		var rows []struct{ Key, Value string }
		if err := json.Unmarshal([]byte(settings.Body), &rows); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range rows {
			if row.Key == "public_flow_enabled" {
				found = true
				if row.Value != map[bool]string{true: "true", false: "false"}[enabled] {
					t.Fatal("checkbox did not save", row.Value)
				}
			}
		}
		if !found {
			t.Fatal("public flow setting missing")
		}
	}
}

// Known practice-area ids in an agent request do not need the public picker.
// This exercises core payment and attachment even while its directory read is pending.
func TestPass2PublicServerFees(t *testing.T) {
	for _, mode := range []string{"standard", "emergency", "off"} {
		enabled := mode != "off"
		urgent := mode == "emergency"
		t.Run(mode, func(t *testing.T) {
			k := installed(t)
			k.firm()
			k.enablePublic()
			k.LawPay.Configure()
			k.coreFees(enabled, 16300, 42700)
			p := k.public("pass2-agent")
			p.start()
			lead := k.str(k.want(p.lead(k.email("server"), k.phone(), "Avery", "Sample"), 201), "lead_id")
			date, clock := k.bookable(urgent)
			booked := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": date, "time": clock, "format": "in_person", "emergency": urgent}), 200)
			p.tok = k.str(booked, "step_token")
			body := map[string]any{"step_token": p.tok, "lead_id": lead}
			if enabled {
				paymentPage := k.want(p.browser("GET", "/p/intake/payment?lead="+lead+"&step_token="+p.tok, nil), 200)
				amount := "$163.00"
				if urgent {
					amount = "$427.00"
				}
				if !strings.Contains(paymentPage.Body, "Consultation fee: "+amount) || !strings.Contains(paymentPage.Body, "/static/module-card.js") {
					t.Fatal(paymentPage.Body)
				}
				body["method"], body["payment_token"] = "card", fakeCardToken(t)
				body["amount_cents"] = 16300
				if urgent {
					body["amount_cents"] = 42700
				}
			}
			beforeP := k.payments()
			if !enabled {
				bookingPage := k.want(p.browser("GET", "/p/intake/booking?lead="+lead+"&step_token="+p.tok, nil), 200)
				bookingForm := publicFormP2(t, bookingPage.Body, "/p/intake/api/public/book")
				questionnaire := k.want(p.browser("POST", "", &bookingForm), 200)
				if !strings.Contains(questionnaire.Loc, "/questionnaire") || mentionsFeeP2(questionnaire.Body) {
					t.Fatal(questionnaire.Body)
				}
				p.tok = stepToken(questionnaire.Body)
				p.moduleCSRF = hiddenValue(questionnaire.Body, "module_csrf")
				body["step_token"] = p.tok
			}
			expectedStatus := 201
			if !enabled {
				expectedStatus = 200
			}
			result := k.want(p.do("POST", "/p/intake/api/public/pay", body), expectedStatus)
			if enabled {
				want := "16300"
				if urgent {
					want = "42700"
				}
				if result.JSON["paid"] != true || len(k.LawPay.Charges()) != 1 || k.LawPay.Charges()[0].Amount != want || k.payments() != beforeP+1 {
					t.Fatal(result.Body)
				}
			} else if k.moduleCount(`SELECT count(*) FROM continuation_decisions WHERE workflow_key=$1 AND payment_method='none' AND amount_cents=0`, "public:"+lead) != 1 || len(k.LawPay.Charges()) != 0 || k.payments() != beforeP {
				t.Fatal(result.Body)
			}
			page := k.want(p.browser("GET", "/p/intake/questionnaire?lead="+lead+"&step_token="+p.tok, nil), 200)
			f := publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
			for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("answer"), "phone": k.phone(), "situation": "Sample contract question.", "consent": "true"} {
				f.set(t, name, value)
			}
			k.want(p.browser("POST", "", &f), 200)
		})
	}
}

func TestPass2LinkedProcessorEmergency(t *testing.T) {
	k := installed(t)
	k.firm()
	k.coreFees(true, 16300, 42700)
	ctl := &payCtl{}
	k.installProcessor(ctl)
	f := k.newStaffForm("card")
	f.set(t, "emergency", "true")
	f.set(t, "payment_token", fakeCardToken(t))
	var result coretest.Resp
	k.whileRunning(func() { result = k.submitStaffForm(f) })
	k.want(result, 200)
	payment := k.moduleString(`SELECT payment_id FROM intake_calls WHERE idempotency_key=$1`, f.values.Get("idempotency_key"))
	if ctl.processor.Charges() != 1 || k.Count(`SELECT count(*) FROM core.payments WHERE id=$1 AND amount_cents=42700`, payment) != 1 {
		t.Fatal("linked processor did not record the core emergency amount")
	}
}

func TestPass2PublicUnsetFee(t *testing.T) {
	for _, urgent := range []bool{false, true} {
		t.Run(map[bool]string{false: "standard", true: "emergency"}[urgent], func(t *testing.T) {
			k := installed(t)
			k.firm()
			k.enablePublic()
			k.LawPay.Configure()
			if urgent {
				k.coreFees(true, 16300, "")
			} else {
				k.coreFees(true, "", 42700)
			}
			p := k.public("pass2-unset")
			p.start()
			lead := k.str(k.want(p.lead(k.email("unset"), k.phone(), "Avery", "Sample"), 201), "lead_id")
			date, clock := k.bookable(urgent)
			booked := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": date, "time": clock, "format": "in_person", "emergency": urgent}), 200)
			p.tok = k.str(booked, "step_token")
			page := k.want(p.browser("GET", "/p/intake/payment?lead="+lead+"&step_token="+p.tok, nil), 200)
			if !strings.Contains(page.Body, "The firm will contact you about the consultation fee.") || strings.Contains(page.Body, "Admin") || !strings.Contains(page.Body, "id=\"public-payment\"") || len(k.LawPay.Charges()) != 0 {
				t.Fatal(page.Body)
			}
			beforeM := k.matters()
			f := publicFormP2(t, page.Body, "/p/intake/api/public/pay")
			page = k.want(p.browser("POST", "", &f), 200)
			if !strings.Contains(page.Body, "Your appointment is confirmed.") || k.moduleString(`SELECT fee_status FROM leads WHERE id=$1`, lead) != "fee due" || k.matters() != beforeM+1 || len(k.LawPay.Charges()) != 0 || k.Count(`SELECT count(*) FROM core.notifications WHERE title='Public intake booked; contact the client about the consultation fee'`) == 0 {
				t.Fatal(page.Body)
			}
		})
	}
}

// mentionsFeeP2 reports whether a page talks about a fee. It matches whole
// words only, so a random hex token such as a CSRF value cannot trip it.
func mentionsFeeP2(body string) bool {
	return feeWordP2.MatchString(body)
}

var feeWordP2 = regexp.MustCompile(`(?i)\bfees?\b`)
