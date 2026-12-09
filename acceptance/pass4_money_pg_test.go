package acceptance

import (
	"errors"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPass4MoneyDeclinePriceChange(t *testing.T) {
	for _, channel := range []string{"public", "staff"} {
		t.Run(channel, func(t *testing.T) {
			k, _ := switchKitP2(t)
			var p *pub
			var f staffBrowserForm
			if channel == "public" {
				p, _, f = startPublicP4(k, "telephone")
				page := k.want(p.browser("POST", "", &f), 200)
				p.tok = stepToken(page.Body)
				f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
			} else {
				f = k.newStaffForm("card")
			}
			submit := func(f staffBrowserForm) coretest.Resp {
				if p != nil {
					return p.browser("POST", "", &f)
				}
				return k.submitStaffForm(f)
			}
			k.LawPay.Decline()
			f.set(t, "payment_token", fakeCardToken(t))
			page := k.want(submit(f), 402)
			if p != nil {
				f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
			} else {
				f = k.staffForm(page.Body)
			}
			k.coreFees(true, 19100, 42700)
			k.LawPay.Approve()
			f.set(t, "payment_token", fakeCardToken(t))
			page = k.want(submit(f), 409)
			if !strings.Contains(page.Body, "$191.00") || len(k.LawPay.Charges()) != 1 {
				t.Fatal("changed price was not shown before charging", page.Body)
			}
			if p != nil {
				f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
			} else {
				f = k.staffForm(page.Body)
			}
			f.set(t, "payment_token", fakeCardToken(t))
			k.want(submit(f), 200)
			k.want(submit(f), 200)
			if len(k.LawPay.Charges()) != 2 || k.LawPay.Charges()[1].Amount != "19100" || k.payments() != 1 {
				t.Fatal(k.LawPay.Charges())
			}
		})
	}
}

type rejectOnceP4 struct {
	armed  atomic.Bool
	bearer string
}

func (f *rejectOnceP4) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("local core only")
	}
	if r.URL.Path == "/api/v1/operating/pay" && f.armed.CompareAndSwap(true, false) {
		r = r.Clone(r.Context())
		r.Header = r.Header.Clone()
		r.Header.Set("Authorization", "Bearer "+f.bearer)
	}
	return http.DefaultTransport.RoundTrip(r)
}
func TestPass4MoneyEmergencyAfterRejected(t *testing.T) {
	k := newKit(t)
	tr := &rejectOnceP4{}
	k.coreHTTP = &http.Client{Transport: tr}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.LawPay.Configure()
	k.LawPay.Approve()
	k.coreFees(true, 16300, 42700)
	narrow := k.Admin.Must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "Synthetic card refusal", "module_id": "intake", "scopes": []string{"payments:read"}, "approved_scopes": []string{"payments:read", "payments:write"}})
	tr.bearer = k.str(narrow, "secret")
	f := k.newStaffForm("card")
	old := f.values.Get("idempotency_key")
	f.set(t, "payment_token", fakeCardToken(t))
	tr.armed.Store(true)
	page := k.want(k.submitStaffForm(f), 402)
	f = k.staffForm(page.Body)
	if f.values.Get("idempotency_key") == old {
		t.Fatal("rejected card kept workflow key")
	}
	f.set(t, "emergency", "true")
	f.set(t, "payment_token", fakeCardToken(t))
	k.want(k.submitStaffForm(f), 200)
	k.want(k.submitStaffForm(f), 200)
	if len(k.LawPay.Charges()) != 1 || k.LawPay.Charges()[0].Amount != "42700" || k.payments() != 1 {
		t.Fatal(k.LawPay.Charges())
	}
}

func TestPass4MoneyFeesOffAtPay(t *testing.T) {
	for _, when := range []string{"before submit", "at charge"} {
		t.Run(when, func(t *testing.T) {
			k, tr := switchKitP2(t)
			p, lead, f := startPublicP4(k, "telephone")
			page := k.want(p.browser("POST", "", &f), 200)
			f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
			f.set(t, "payment_token", fakeCardToken(t))
			if when == "at charge" {
				tr.beforeCharge = func() { k.coreFees(false, 16300, 42700) }
				tr.armed.Store(true)
			} else {
				k.coreFees(false, 16300, 42700)
			}
			page = k.want(p.browser("POST", "", &f), 200)
			if !strings.Contains(page.Body, "No charge was made.") || len(k.LawPay.Charges()) != 0 || k.payments() != 0 || k.moduleString(`SELECT fee_status FROM leads WHERE id=$1`, lead) != "off" {
				t.Fatal(page.Body)
			}
			k.want(p.browser("POST", "", &f), 200)
			if len(k.LawPay.Charges()) != 0 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 || len(confirmationMailsP4(k)) != 1 {
				t.Fatal("fees-off replay duplicated work")
			}
		})
	}
}

// This compatibility response models the announced core refusal. The pinned
// core does not emit it yet. Every successful charge still uses real core.
type changedFeeP4 struct {
	armed  atomic.Bool
	before func()
}

func (f *changedFeeP4) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("local core only")
	}
	if r.URL.Path == "/api/v1/operating/pay" && f.armed.CompareAndSwap(true, false) {
		f.before()
		return &http.Response{StatusCode: 409, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"consult_fee_changed","details":{"amount_cents":19300,"enabled":true}}`)), Request: r}, nil
	}
	return http.DefaultTransport.RoundTrip(r)
}
func TestPass4MoneyCoreFeeChanged(t *testing.T) {
	for _, channel := range []string{"public", "staff"} {
		t.Run(channel, func(t *testing.T) {
			k := newKit(t)
			tr := &changedFeeP4{}
			k.coreHTTP = &http.Client{Transport: tr}
			k.Install(k.signed)
			k.ApproveAll("intake")
			k.firm()
			k.enablePublic()
			k.LawPay.Configure()
			k.LawPay.Approve()
			k.coreFees(true, 16300, 42700)
			var p *pub
			var f staffBrowserForm
			var key string
			if channel == "public" {
				var lead string
				p, lead, f = startPublicP4(k, "telephone")
				page := k.want(p.browser("POST", "", &f), 200)
				f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
				key = "public:" + lead
			} else {
				f = k.newStaffForm("card")
				date, clock := k.bookable(false)
				f.set(t, "appointment_choice", "book")
				f.set(t, "date", date)
				f.set(t, "time", clock)
				f.set(t, "format", "telephone")
				key = f.values.Get("idempotency_key")
			}
			submit := func(f staffBrowserForm) coretest.Resp {
				if p != nil {
					return p.browser("POST", "", &f)
				}
				return k.submitStaffForm(f)
			}
			f.set(t, "payment_token", fakeCardToken(t))
			tr.before = func() { k.coreFees(true, 19300, 42700) }
			tr.armed.Store(true)
			page := k.want(submit(f), 409)
			if len(k.LawPay.Charges()) != 0 || !strings.Contains(page.Body, "$193.00") || k.moduleCount(`SELECT count(*) FROM continuation_decisions WHERE workflow_key=$1`, key) != 0 {
				t.Fatal(page.Body)
			}
			old := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key)
			if p != nil {
				f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
			} else {
				if k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 0 {
					t.Fatal("changed fee kept the old booking hold")
				}
				f = k.staffForm(page.Body)
				key = f.values.Get("idempotency_key")
			}
			f.set(t, "payment_token", fakeCardToken(t))
			k.want(submit(f), 200)
			k.want(submit(f), 200)
			if len(k.LawPay.Charges()) != 1 || k.LawPay.Charges()[0].Amount != "19300" || k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key) == old || k.moduleCount(`SELECT count(*) FROM bookings`) != 1 {
				t.Fatal("changed fee did not reset the uncharged intent and finish its booking once")
			}
		})
	}
}

func TestPass4MoneyStaffFeesOffAtPay(t *testing.T) {
	k, tr := switchKitP2(t)
	f := k.newStaffForm("card")
	date, clock := k.bookable(false)
	f.set(t, "appointment_choice", "book")
	f.set(t, "date", date)
	f.set(t, "time", clock)
	f.set(t, "format", "telephone")
	old := f.values.Get("idempotency_key")
	f.set(t, "payment_token", fakeCardToken(t))
	tr.beforeCharge = func() { k.coreFees(false, 16300, 42700) }
	tr.armed.Store(true)
	page := k.want(k.submitStaffForm(f), 422)
	if k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, old) != 0 {
		t.Fatal("fee refusal kept the old booking hold")
	}
	retry := k.staffForm(page.Body)
	if retry.values.Get("method") != "none" || retry.values.Get("idempotency_key") == old {
		t.Fatal("fees-off form needs an uncharged workflow key for its no-payment choice")
	}
	k.want(k.submitStaffForm(retry), 200)
	k.want(k.submitStaffForm(retry), 200)
	if len(k.LawPay.Charges()) != 0 || k.payments() != 0 || k.moduleCount(`SELECT count(*) FROM intake_calls WHERE idempotency_key=$1 AND payment_method='none' AND matter_id IS NOT NULL`, retry.values.Get("idempotency_key")) != 1 {
		t.Fatal("fees-off staff retry did not save once without payment")
	}
	if k.moduleCount(`SELECT count(*) FROM bookings`) != 1 || len(confirmationMailsP4(k)) != 1 {
		t.Fatal("fees-off staff booking or confirmation did not finish once")
	}
}

func TestPass4MoneyStaffUnsetPriceReview(t *testing.T) {
	for _, scenario := range []string{"loaded unset", "unset at charge"} {
		t.Run(scenario, func(t *testing.T) {
			k, tr := switchKitP2(t)
			if scenario == "loaded unset" {
				k.coreFees(true, "", 42700)
			}
			f := k.newStaffForm("card")
			date, clock := k.bookable(false)
			f.set(t, "appointment_choice", "book")
			f.set(t, "date", date)
			f.set(t, "time", clock)
			f.set(t, "format", "telephone")
			if scenario == "unset at charge" {
				f.set(t, "payment_token", fakeCardToken(t))
				tr.beforeCharge = func() { k.coreFees(true, "", 42700) }
				tr.armed.Store(true)
				page := k.want(k.submitStaffForm(f), 422)
				f = k.staffForm(page.Body)
			}
			if f.values.Get("quoted_standard_cents") != "" {
				t.Fatal("expected a form without a configured price")
			}
			k.coreFees(true, 19300, 42700)
			f.set(t, "payment_token", fakeCardToken(t))
			page := k.want(k.submitStaffForm(f), 409)
			if len(k.LawPay.Charges()) != 0 || !strings.Contains(page.Body, "$193.00") {
				t.Fatal("newly set price was not reviewed before charging")
			}
			f = k.staffForm(page.Body)
			f.set(t, "payment_token", fakeCardToken(t))
			k.want(k.submitStaffForm(f), 200)
			k.want(k.submitStaffForm(f), 200)
			if len(k.LawPay.Charges()) != 1 || k.LawPay.Charges()[0].Amount != "19300" || k.moduleCount(`SELECT count(*) FROM bookings`) != 1 {
				t.Fatal("price review did not finish one booking and charge")
			}
		})
	}
}
