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

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestPass6CardAPIQuotes(t *testing.T) {
	for _, channel := range []string{"staff", "public"} {
		for _, emergency := range []bool{false, true} {
			label := "standard"
			if emergency {
				label = "emergency"
			}
			t.Run(channel+"/"+label, func(t *testing.T) {
				k, _ := moneyKitP5(t)
				var p *pub
				var f staffBrowserForm
				if channel == "public" && emergency {
					p = k.public("pass6-emergency-api")
					p.start()
					lead := k.str(k.want(p.lead(k.email("quote"), k.phone(), "Avery", "Sample"), 201), "lead_id")
					date, clock := k.bookable(true)
					booked := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": date, "time": clock, "format": "in_person", "emergency": true}), 200)
					p.tok = k.str(booked, "step_token")
					f = paymentFormP2(p, lead)
				} else {
					p, f = moneyFormP5(k, channel)
					if emergency {
						f.set(t, "emergency", "true")
					}
				}
				field := "amount_cents"
				amount := 16300
				if emergency {
					amount = 42700
				}
				if p == nil {
					field = "quoted_standard_cents"
					if emergency {
						field = "quoted_emergency_cents"
					}
				}
				body := map[string]any{}
				for key, values := range f.values {
					if key != "_return" && key != "context" {
						body[key] = values[0]
					}
				}
				body["payment_token"] = fakeCardToken(t)
				if p != nil {
					p.moduleCSRF = f.values.Get("module_csrf")
				}
				submit := func() coretest.Resp {
					if p != nil {
						return p.do("POST", "/p/intake/api/public/pay", body)
					}
					return k.do(coretest.Staff, "POST", "/api/phone-intake", "", body)
				}
				delete(body, field)
				r := k.want(submit(), 400)
				if r.JSON["code"] != "validation" {
					t.Fatal(r.Body)
				}
				body[field] = amount
				k.coreFees(true, 19300, 45700)
				r = k.want(submit(), 409)
				want := float64(19300)
				if emergency {
					want = 45700
				}
				if r.JSON["code"] != "consult_fee_changed" || r.JSON["amount_cents"] != want || r.JSON["enabled"] != true {
					t.Fatal(r.Body)
				}
				if len(k.LawPay.Charges()) != 0 || k.moduleCount(`SELECT count(*) FROM card_intents`) != 0 {
					t.Fatal("unconfirmed API request created a card intent or charge")
				}
				body[field] = int(want)
				// Staff emergency needs an emergency slot rather than the old standard slot.
				if p == nil && emergency {
					date, clock := k.bookable(true)
					body["date"], body["time"] = date, clock
				}
				k.want(submit(), 201)
				k.want(submit(), 200)
				if len(k.LawPay.Charges()) != 1 || k.payments() != 1 || k.LawPay.Charges()[0].Amount != jsonNumberP2(int(want)) {
					t.Fatal(k.LawPay.Charges())
				}
			})
		}
	}
}

func TestPass6PublicDeclinePriceReturns(t *testing.T) {
	k, _ := switchKitP2(t)
	k.coreFees(true, 17500, 42700)
	p, lead := bookedPublicP2(k)
	f := paymentFormP2(p, lead)
	page := k.want(k.do(coretest.Staff, "GET", "/lead?lead="+lead, "", nil), 200)
	if strings.Contains(page.Body, "Portal access not made.") {
		t.Fatal("unbooked public portal status shown as failure", page.Body)
	}
	k.LawPay.Decline()
	f.set(t, "payment_token", fakeCardToken(t))
	k.want(p.browser("POST", "", &f), 402)
	old := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, "public:"+lead)
	k.coreFees(true, 20000, 42700)
	f = paymentFormP2(p, lead)
	if f.values.Get("amount_cents") != "20000" {
		t.Fatal("page did not show $200")
	}
	k.coreFees(true, 17500, 42700)
	k.LawPay.Approve()
	f.set(t, "payment_token", fakeCardToken(t))
	page = k.want(p.browser("POST", "", &f), 409)
	if !strings.Contains(page.Body, "$175.00") || len(k.LawPay.Charges()) != 1 {
		t.Fatal(page.Body)
	}
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	f.set(t, "payment_token", fakeCardToken(t))
	k.want(p.browser("POST", "", &f), 200)
	k.want(p.browser("POST", "", &f), 200)
	if old == k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, "public:"+lead) || len(k.LawPay.Charges()) != 2 || k.LawPay.Charges()[1].Amount != "17500" || k.payments() != 1 {
		t.Fatal("price confirmation or replay failed", k.LawPay.Charges())
	}
}

// Reproduce either historical body at the real core, then lose its response.
// Recovery requests pass through unchanged for byte-for-byte comparison.
type upgradeTransportP6 struct {
	omit   bool
	first  atomic.Bool
	bodies [][]byte
	keys   []string
}

func (f *upgradeTransportP6) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("local core only")
	}
	if r.Method != "POST" || r.URL.Path != "/api/v1/operating/pay" {
		return http.DefaultTransport.RoundTrip(r)
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	first := f.first.CompareAndSwap(false, true)
	if first && f.omit {
		// Match the pre-Pass-5 struct's field order as well as its fields.
		// Core binds the raw request body to the idempotency key.
		var body struct {
			TokenID         string `json:"token_id"`
			FeeType         string `json:"fee_type"`
			ContactID       string `json:"contact_id,omitempty"`
			IntakeReference string `json:"intake_reference"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, err
		}
		raw, _ = json.Marshal(body)
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil }
	f.bodies = append(f.bodies, raw)
	f.keys = append(f.keys, r.Header.Get("Idempotency-Key"))
	res, err := http.DefaultTransport.RoundTrip(r)
	if first && err == nil && res.StatusCode == 200 {
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, errors.New("synthetic old build lost response")
	}
	return res, err
}
func TestPass6LawPayUpgradeRecovery(t *testing.T) {
	for _, omit := range []bool{true, false} {
		label := "before expected amount"
		if !omit {
			label = "pass5 before shape tracking"
		}
		t.Run(label, func(t *testing.T) {
			k := newKit(t)
			tr := &upgradeTransportP6{omit: omit}
			k.coreHTTP = &http.Client{Transport: tr}
			k.Install(k.signed)
			k.ApproveAll("intake")
			k.firm()
			k.LawPay.Configure()
			k.LawPay.Approve()
			k.coreFees(true, 16300, 42700)
			f := k.newStaffForm("card")
			f.set(t, "payment_token", fakeCardToken(t))
			k.want(k.submitStaffForm(f), 502)
			if len(k.LawPay.Charges()) != 1 {
				t.Fatal("historical charge did not reach the local processor")
			}
			// An older installation had no body-shape row.
			if _, err := k.ModuleDB("intake").Exec(`DELETE FROM lawpay_charge_shapes`); err != nil {
				t.Fatal(err)
			}
			k.coreFees(true, 19300, 42700)
			k.want(k.submitStaffForm(f), 200)
			k.want(k.submitStaffForm(f), 200)
			last := len(tr.bodies) - 1
			var original, replayed any
			json.Unmarshal(tr.bodies[0], &original)
			json.Unmarshal(tr.bodies[last], &replayed)
			a, _ := json.Marshal(original)
			b, _ := json.Marshal(replayed)
			if !bytes.Equal(a, b) || !bytes.Equal(tr.bodies[0], tr.bodies[last]) || tr.keys[0] != tr.keys[last] || len(k.LawPay.Charges()) != 1 || k.payments() != 1 {
				t.Fatal("upgrade changed original body or charged again")
			}
			expected := "false"
			if !omit {
				expected = "true"
			}
			if k.moduleString(`SELECT expected_amount_sent::text FROM lawpay_charge_shapes`) != expected {
				t.Fatal("body shape not recorded")
			}
		})
	}
}

// Optional fee reads and follow-up failures use only the local core.
type followupTransportP6 struct {
	feeUnavailable    atomic.Bool
	portalUnavailable atomic.Bool
	mailLost          atomic.Bool
	lostBefore        bool
}

func (f *followupTransportP6) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("local core only")
	}
	if r.URL.Path == "/api/v1/payments/consult-fees" && f.feeUnavailable.Load() {
		return nil, errors.New("synthetic fee read unavailable")
	}
	if r.URL.Path == "/api/v1/client-access" && r.Method == "POST" && f.portalUnavailable.CompareAndSwap(true, false) {
		return nil, errors.New("synthetic portal unavailable")
	}
	if r.URL.Path == "/api/v1/mail/messages" && f.mailLost.CompareAndSwap(true, false) {
		if f.lostBefore {
			return nil, errors.New("synthetic mail unavailable before send")
		}
		res, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			return nil, err
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, errors.New("synthetic sent mail response lost")
	}
	return http.DefaultTransport.RoundTrip(r)
}
func TestPass6ConfirmationRetryContent(t *testing.T) {
	for _, scenario := range []string{"failed", "lost before send", "lost after send"} {
		t.Run(scenario, func(t *testing.T) {
			k := newKit(t)
			tr := &followupTransportP6{}
			k.coreHTTP = &http.Client{Transport: tr}
			k.Install(k.signed)
			k.ApproveAll("intake")
			k.firm()
			k.enablePublic()
			k.coreFees(true, "", 42700)
			p, lead, f := startPublicP4(k, "telephone")
			page := k.want(p.browser("POST", "", &f), 200)
			f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
			tr.portalUnavailable.Store(true)
			if scenario == "failed" {
				k.Mail.SetReject(true)
			} else {
				tr.mailLost.Store(true)
				tr.lostBefore = scenario == "lost before send"
			}
			k.want(p.browser("POST", "", &f), 200)
			if k.moduleString(`SELECT portal_status FROM lead_portal_access WHERE lead_id=$1`, lead) != "core_unavailable" {
				t.Fatal("portal did not fail first")
			}
			k.Mail.SetReject(false)
			k.want(p.browser("POST", "", &f), 200)
			k.want(p.browser("POST", "", &f), 200)
			mails := confirmationMailsP4(k)
			if len(mails) != 1 {
				t.Fatal("confirmation delivery count", len(mails))
			}
			if !strings.Contains(mails[0], "Amount paid: none yet.") || !strings.Contains(mails[0], "The consultation fee is due.") || strings.Contains(mails[0], "Amount paid: no charge.") {
				t.Fatal(mails[0])
			}
			hasLink := strings.Contains(mails[0], "/portal/intake/questionnaire?")
			if hasLink != (scenario == "failed") {
				t.Fatal("stale or duplicate confirmation", mails[0])
			}
			if hasLink && !strings.Contains(mails[0], "sign-in details arrive in a separate email") {
				t.Fatal(mails[0])
			}
		})
	}
}
func TestPass6SettingsFeeUnavailable(t *testing.T) {
	k := newKit(t)
	tr := &followupTransportP6{}
	k.coreHTTP = &http.Client{Transport: tr}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	tr.feeUnavailable.Store(true)
	for _, role := range []string{coretest.Admin, coretest.Staff} {
		page := k.want(k.do(role, "GET", "/settings", "", nil), 200)
		if !strings.Contains(page.Body, "Consultation fees are unavailable.") || !strings.Contains(page.Body, "Active practice areas are available") || strings.Contains(page.Body, "Consultation charging: off") {
			t.Fatal(page.Body)
		}
		if role == coretest.Admin && !strings.Contains(page.Body, "Current module settings") {
			t.Fatal("admin settings lost")
		}
		status := k.want(k.do(role, "GET", "/api/settings/status", "", nil), 200)
		if status.JSON["consult_fees_available"] != false || status.JSON["practice_areas_available"] != true {
			t.Fatal(status.Body)
		}
	}
}
