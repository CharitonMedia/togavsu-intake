package acceptance

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	intake "github.com/CharitonMedia/togavsu-intake"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Change the real admin setting immediately before the charge reaches core.
// No processor response or receipt is fabricated.
type feeSwitchP2 struct {
	armed        atomic.Bool
	beforeCharge func()
	mu           sync.Mutex
	steps        []string
}

func (f *feeSwitchP2) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("local core only")
	}
	if r.URL.Path == "/api/v1/operating/pay" && f.armed.CompareAndSwap(true, false) {
		f.beforeCharge()
	}
	if r.URL.Path == "/api/v1/events" {
		f.mu.Lock()
		f.steps = append(f.steps, r.Header.Get(modulekit.PublicStepHeader))
		f.mu.Unlock()
	}
	return http.DefaultTransport.RoundTrip(r)
}
func switchKitP2(t *testing.T) (*kit, *feeSwitchP2) {
	f := &feeSwitchP2{}
	k := newKit(t)
	k.coreHTTP = &http.Client{Transport: f}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.LawPay.Approve()
	k.coreFees(true, 16300, 42700)
	return k, f
}
func bookedPublicP2(k *kit) (*pub, string) {
	k.t.Helper()
	p := k.public("fix1-browser")
	p.start()
	lead := k.str(k.want(p.lead(k.email("fix1"), k.phone(), "Avery", "Sample"), 201), "lead_id")
	page := k.want(p.browser("GET", "/p/intake/booking?lead="+lead+"&step_token="+p.tok, nil), 200)
	form := publicFormP2(k.t, page.Body, "/p/intake/api/public/book")
	page = k.want(p.browser("POST", "", &form), 200)
	p.tok = stepToken(page.Body)
	p.moduleCSRF = hiddenValue(page.Body, "module_csrf")
	return p, lead
}
func paymentFormP2(p *pub, lead string) staffBrowserForm {
	page := p.k.want(p.browser("GET", "/p/intake/payment?lead="+lead+"&step_token="+p.tok, nil), 200)
	return publicFormP2(p.k.t, page.Body, "/p/intake/api/public/pay")
}
func TestPass2Fix1FeeRefusalRetry(t *testing.T) {
	for _, channel := range []string{"staff", "public"} {
		for _, code := range []string{"consult_fee_off", "consult_fee_unset"} {
			t.Run(channel+"/"+code, func(t *testing.T) {
				k, transport := switchKitP2(t)
				transport.beforeCharge = func() {
					if code == "consult_fee_off" {
						k.coreFees(false, 16300, 42700)
					} else {
						k.coreFees(true, "", 42700)
					}
				}
				var f staffBrowserForm
				var p *pub
				var lead, key string
				if channel == "staff" {
					f = k.newStaffForm("card")
					key = f.values.Get("idempotency_key")
				} else {
					p, lead = bookedPublicP2(k)
					f = paymentFormP2(p, lead)
					key = "public:" + lead
				}
				token := fakeCardToken(t)
				f.set(t, "payment_token", token)
				transport.armed.Store(true)
				if channel == "staff" {
					k.want(k.submitStaffForm(f), 422)
				} else {
					// Agents retain the fee refusal. Browser off/unset fallback is
					// covered separately and now finishes without a card charge.
					k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "lead_id": lead, "method": "card", "payment_token": token, "amount_cents": 16300}), 422)
				}
				old := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key)
				if k.moduleCount(`SELECT count(*) FROM card_rejections WHERE intent_id=$1 AND code=$2`, old, code) != 1 || len(k.LawPay.Charges()) != 0 {
					t.Fatal("refusal was not terminal before the gateway")
				}
				k.coreFees(true, 19100, 42700)
				before := k.payments()
				// Reusing even the unsent token is safe; the intent and core key must rotate.
				if channel == "staff" {
					page := k.want(k.submitStaffForm(f), 409)
					if len(k.LawPay.Charges()) != 0 || !strings.Contains(page.Body, "$191.00") {
						t.Fatal("new price not reviewed")
					}
					f = k.staffForm(page.Body)
					key = f.values.Get("idempotency_key")
					f.set(t, "payment_token", token)
					k.want(k.submitStaffForm(f), 200)
				} else {
					page := k.want(p.browser("POST", "", &f), 409)
					if len(k.LawPay.Charges()) != 0 || !strings.Contains(page.Body, "$191.00") {
						t.Fatal("new price not reviewed")
					}
					f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
					f.set(t, "payment_token", token)
					k.want(p.browser("POST", "", &f), 200)
				}
				next := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key)
				if old == next || len(k.LawPay.Charges()) != 1 || k.LawPay.Charges()[0].Amount != "19100" || k.payments() != before+1 {
					t.Fatalf("retry did not charge once at current fee: %v", k.LawPay.Charges())
				}
				if k.Count(`SELECT count(*) FROM core.payments WHERE amount_cents=19100 AND status='completed'`) != 1 {
					t.Fatal("current receipt not recorded")
				}
			})
		}
	}
}
func TestPass2Fix1PublicDeclineFreshCard(t *testing.T) {
	k, _ := switchKitP2(t)
	p, lead := bookedPublicP2(k)
	f := paymentFormP2(p, lead)
	k.LawPay.Decline()
	f.set(t, "payment_token", fakeCardToken(t))
	page := k.want(p.browser("POST", "", &f), 402)
	retry := publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	if retry.values.Get("payment_token") != "" {
		t.Fatal("declined token rendered again")
	}
	k.LawPay.Approve()
	retry.set(t, "payment_token", fakeCardToken(t))
	k.want(p.browser("POST", "", &retry), 200)
	if len(k.LawPay.Charges()) != 2 || k.payments() != 1 {
		t.Fatal("fresh card did not complete one payment")
	}
}
func fillQuestionnaireP2(t *testing.T, f *staffBrowserForm) {
	for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": "avery@example.test", "phone": "+15555550101", "situation": "A sample question.", "consent": "true"} {
		f.set(t, name, value)
	}
}
func TestPass2Fix1PublicQuestionnaire(t *testing.T) {
	k, transport := switchKitP2(t)
	p, lead := bookedPublicP2(k)
	f := paymentFormP2(p, lead)
	f.set(t, "payment_token", fakeCardToken(t))
	page := k.want(p.browser("POST", "", &f), 200)
	q := publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
	fillQuestionnaireP2(t, &q)
	q.set(t, "first_name", "")
	q.set(t, "situation", "Keep my typed description <and> punctuation.")
	page = k.want(p.browser("POST", "", &q), 422)
	retry := publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
	if retry.values.Get("situation") != q.values.Get("situation") || !strings.Contains(page.Body, "Please answer the required questions, then submit again.") || strings.Contains(page.Body, `href="/m/intake/static/style.css"`) {
		t.Fatal(page.Body)
	}
	retry.set(t, "first_name", "Avery")
	transport.mu.Lock()
	transport.steps = nil
	transport.mu.Unlock()
	k.want(p.browser("POST", "", &retry), 200)
	transport.mu.Lock()
	steps := append([]string{}, transport.steps...)
	transport.mu.Unlock()
	if len(steps) == 0 {
		t.Fatal("no submission core event")
	}
	for _, step := range steps {
		if step == "" {
			t.Fatal("public submission dropped the core step")
		}
	}
	before := k.moduleCount(`SELECT count(*) FROM answer_edits`)
	retry.set(t, "situation", "Do not overwrite submitted answers.")
	page = k.want(p.browser("POST", "", &retry), 409)
	if !strings.Contains(page.Body, "These answers are already submitted. Call the firm to change them.") || k.moduleCount(`SELECT count(*) FROM answer_edits`) != before {
		t.Fatal(page.Body)
	}
	saved := k.moduleString(`SELECT value_json FROM answers WHERE send_id=$1 AND question_id='situation'`, lead)
	if !strings.Contains(saved, "Keep my typed description") {
		t.Fatal(saved)
	}
	review := k.want(p.browser("GET", "/p/intake/questionnaire?lead="+lead+"&step_token="+p.tok, nil), 200)
	if strings.Contains(review.Body, `action="/p/intake/api/public/questionnaire"`) {
		t.Fatal("review allowed resubmit")
	}
	// A staff reopen is represented by the existing send state, never a public flag.
	if _, err := k.ModuleDB("intake").Exec(`UPDATE form_sends SET state='sent' WHERE id=$1`, lead); err != nil {
		t.Fatal(err)
	}
	k.want(p.browser("POST", "", &retry), 200)
}
func TestPass2Fix1PublicExpiredForms(t *testing.T) {
	k, _ := switchKitP2(t)
	p, lead := bookedPublicP2(k)
	for _, field := range []string{"module_csrf", "step_token"} {
		t.Run(field, func(t *testing.T) {
			f := paymentFormP2(p, lead)
			f.set(t, field, "invalid")
			status := 403
			if field == "step_token" {
				// Valid module CSRF for the tampered token reaches step verification.
				secret, err := intake.New(intake.Config{Core: k.modCore, Token: k.modToken}).GetSecret(context.Background(), "public-step-signing")
				if err != nil {
					t.Fatal(err)
				}
				key, err := hex.DecodeString(secret)
				if err != nil {
					t.Fatal(err)
				}
				mac := hmac.New(sha256.New, key)
				mac.Write([]byte("csrf:intake:invalid"))
				f.set(t, "module_csrf", hex.EncodeToString(mac.Sum(nil)))
				status = 401
			}
			page := k.want(p.browser("POST", "", &f), status)
			if !strings.Contains(page.Body, "This page expired. Go back to the start and try again.") || !strings.Contains(page.Body, `href="/p/intake/start"`) || !strings.Contains(page.Body, `href="/p/intake/static/style.css"`) {
				t.Fatal(page.Body)
			}
		})
	}
}
func TestPass2Fix1PublicConcurrentFeesOffBook(t *testing.T) {
	k, _ := switchKitP2(t)
	beforeM := k.matters()
	k.coreFees(false, 16300, 42700)
	p := k.public("concurrent-off")
	p.start()
	lead := k.str(k.want(p.lead(k.email("off"), k.phone(), "Avery", "Sample"), 201), "lead_id")
	page := k.want(p.browser("GET", "/p/intake/booking?lead="+lead+"&step_token="+p.tok, nil), 200)
	f := publicFormP2(t, page.Body, "/p/intake/api/public/book")
	start := make(chan struct{})
	results := make(chan coretest.Resp, 2)
	for range 2 {
		go func() { <-start; results <- p.browser("POST", "", &f) }()
	}
	close(start)
	successes := 0
	for range 2 {
		r := <-results
		if r.Code == 200 {
			successes++
		} else if r.Code != 409 && r.Code != 401 {
			t.Fatal(r.Code, r.Body)
		}
	}
	if successes < 1 || k.matters() != beforeM+1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 || k.payments() != 0 {
		t.Fatalf("double Book: successes=%d matters=%d before=%d bookings=%d payments=%d", successes, k.matters(), beforeM, k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead), k.payments())
	}
}

// Exercise a price removed after card capture as well as a page opened with it unset.
func TestPass2Fix1PublicUnsetDuringCharge(t *testing.T) {
	k, transport := switchKitP2(t)
	beforeM := k.matters()
	p, lead := bookedPublicP2(k)
	f := paymentFormP2(p, lead)
	f.set(t, "payment_token", fakeCardToken(t))
	transport.beforeCharge = func() { k.coreFees(true, "", 42700) }
	transport.armed.Store(true)
	page := k.want(p.browser("POST", "", &f), 200)
	if !strings.Contains(page.Body, "The firm will contact you about the consultation fee.") || strings.Contains(page.Body, "Admin") || k.matters() != beforeM+1 || len(k.LawPay.Charges()) != 0 || k.moduleString(`SELECT fee_status FROM leads WHERE id=$1`, lead) != "fee due" {
		t.Fatal(page.Body)
	}
}

func TestPass2Fix1FeeResetPreservesCardHistory(t *testing.T) {
	k, transport := switchKitP2(t)
	p, lead := bookedPublicP2(k)
	f := paymentFormP2(p, lead)
	declined := fakeCardToken(t)
	f.set(t, "payment_token", declined)
	k.LawPay.Decline()
	page := k.want(p.browser("POST", "", &f), 402)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	fresh := fakeCardToken(t)
	f.set(t, "payment_token", fresh)
	k.LawPay.Approve()
	transport.beforeCharge = func() { k.coreFees(false, 16300, 42700) }
	transport.armed.Store(true)
	k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "lead_id": lead, "method": "card", "payment_token": fresh, "amount_cents": 16300}), 422)
	// Resolve the refused intent through the rendered staff form.
	home := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), 200)
	resolve := publicFormP2(t, home.Body, "/m/intake/api/leads/"+lead+"/resolve")
	k.want(k.submitStaffForm(resolve), 200)
	if k.moduleCount(`SELECT count(*) FROM approval_resolutions WHERE lead_id=$1`, lead) != 1 {
		t.Fatal("staff did not resolve the old refusal")
	}
	k.coreFees(true, 19100, 42700)
	k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "lead_id": lead, "method": "card", "payment_token": declined, "amount_cents": 19100}), 402)
	if len(k.LawPay.Charges()) != 1 {
		t.Fatal("price reset reused an older declined token")
	}
	k.coreFees(true, 19500, 42700)
	f = paymentFormP2(p, lead)
	f.set(t, "payment_token", fresh)
	k.want(p.browser("POST", "", &f), 200)
	if len(k.LawPay.Charges()) != 2 || k.LawPay.Charges()[1].Amount != "19500" || k.moduleCount(`SELECT count(*) FROM approval_resolutions WHERE lead_id=$1`, lead) != 0 {
		t.Fatal("fresh intent kept an old resolution or wrong charge")
	}
}
