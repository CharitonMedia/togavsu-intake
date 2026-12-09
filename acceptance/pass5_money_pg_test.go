package acceptance

import (
	"bytes"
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

type chargeObservationP5 struct {
	key      string
	expected int
	status   int
}
type chargeTransportP5 struct {
	t      *testing.T
	mu     sync.Mutex
	rows   []chargeObservationP5
	armed  atomic.Bool
	before func()
	lost   atomic.Bool
	reject atomic.Bool
	bearer string
}

func (f *chargeTransportP5) observations() []chargeObservationP5 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]chargeObservationP5(nil), f.rows...)
}
func (f *chargeTransportP5) RoundTrip(r *http.Request) (*http.Response, error) {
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
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var body struct {
		Expected *int `json:"expected_amount_cents"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	expected := -1
	if body.Expected == nil {
		f.t.Error("consultation charge omitted confirmed amount")
	} else {
		expected = *body.Expected
	}
	if f.armed.CompareAndSwap(true, false) {
		f.before()
	}
	if f.reject.CompareAndSwap(true, false) {
		r = r.Clone(r.Context())
		r.Header = r.Header.Clone()
		r.Header.Set("Authorization", "Bearer "+f.bearer)
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil {
		f.mu.Lock()
		f.rows = append(f.rows, chargeObservationP5{r.Header.Get("Idempotency-Key"), expected, res.StatusCode})
		f.mu.Unlock()
		if res.StatusCode == 200 && f.lost.CompareAndSwap(true, false) {
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
			return nil, errors.New("synthetic completed charge response lost")
		}
	}
	return res, err
}
func moneyKitP5(t *testing.T) (*kit, *chargeTransportP5) {
	k := newKit(t)
	tr := &chargeTransportP5{t: t}
	k.coreHTTP = &http.Client{Transport: tr}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.LawPay.Approve()
	k.coreFees(true, 16300, 42700)
	return k, tr
}
func moneyFormP5(k *kit, channel string) (*pub, staffBrowserForm) {
	if channel == "staff" {
		return nil, k.newStaffForm("card")
	}
	p, _, f := startPublicP4(k, "telephone")
	page := k.want(p.browser("POST", "", &f), 200)
	return p, publicFormP2(k.t, page.Body, "/p/intake/api/public/pay")
}
func submitMoneyP5(k *kit, p *pub, f staffBrowserForm) coretest.Resp {
	if p != nil {
		return p.browser("POST", "", &f)
	}
	return k.submitStaffForm(f)
}
func retryMoneyP5(k *kit, p *pub, page coretest.Resp) staffBrowserForm {
	if p != nil {
		return publicFormP2(k.t, page.Body, "/p/intake/api/public/pay")
	}
	return k.staffForm(page.Body)
}

func TestPass5ConfirmedChargePrice(t *testing.T) {
	for _, channel := range []string{"public", "staff"} {
		for _, scenario := range []string{"after page load", "at charge", "off with changed price", "rejected then changed price"} {
			t.Run(channel+"/"+scenario, func(t *testing.T) {
				k, tr := moneyKitP5(t)
				p, f := moneyFormP5(k, channel)
				if scenario == "rejected then changed price" {
					narrow := k.Admin.Must(201, "POST", "/api/v1/api-tokens", map[string]any{"name": "Synthetic card refusal", "module_id": "intake", "scopes": []string{"payments:read"}, "approved_scopes": []string{"payments:read", "payments:write"}})
					tr.bearer = k.str(narrow, "secret")
					tr.reject.Store(true)
					f.set(t, "payment_token", fakeCardToken(t))
					page := k.want(submitMoneyP5(k, p, f), 402)
					f = retryMoneyP5(k, p, page)
				}
				off := scenario == "off with changed price"
				if scenario == "at charge" || off {
					tr.before = func() { k.coreFees(!off, 19300, 42700) }
					tr.armed.Store(true)
				} else {
					k.coreFees(true, 19300, 42700)
				}
				f.set(t, "payment_token", fakeCardToken(t))
				code := 409
				if channel == "public" && scenario == "after page load" {
					code = 422
				}
				page := k.want(submitMoneyP5(k, p, f), code)
				if len(k.LawPay.Charges()) != 0 || k.payments() != 0 {
					t.Fatal("charged unconfirmed terms")
				}
				if off {
					if !strings.Contains(page.Body, "No charge will be made.") && !strings.Contains(page.Body, "Consultation fees are off.") {
						t.Fatal(page.Body)
					}
				} else if !strings.Contains(page.Body, "$193.00") {
					t.Fatal("new price not shown", page.Body)
				}
				prior := tr.observations()
				f = retryMoneyP5(k, p, page)
				if !off {
					f.set(t, "payment_token", fakeCardToken(t))
				}
				k.want(submitMoneyP5(k, p, f), 200)
				k.coreFees(false, 19700, 42900)
				k.want(submitMoneyP5(k, p, f), 200)
				rows := tr.observations()
				if off {
					if len(k.LawPay.Charges()) != 0 || k.payments() != 0 {
						t.Fatal("off confirmation charged")
					}
					return
				}
				if len(k.LawPay.Charges()) != 1 || k.LawPay.Charges()[0].Amount != "19300" || k.payments() != 1 {
					t.Fatal(k.LawPay.Charges())
				}
				final := rows[len(rows)-1]
				if final.expected != 19300 || final.status != 200 {
					t.Fatal(final)
				}
				for _, r := range prior {
					if r.key == final.key {
						t.Fatal("price confirmation reused refused charge key")
					}
					if r.expected != 16300 {
						t.Fatal("old request did not carry displayed price", r)
					}
				}
			})
		}
	}
}
func TestPass5CompletedChargeRecovery(t *testing.T) {
	for _, channel := range []string{"public", "staff"} {
		for _, enabled := range []bool{true, false} {
			label := "price changed"
			if !enabled {
				label = "fees off"
			}
			t.Run(channel+"/"+label, func(t *testing.T) {
				k, tr := moneyKitP5(t)
				p, f := moneyFormP5(k, channel)
				f.set(t, "payment_token", fakeCardToken(t))
				tr.lost.Store(true)
				k.want(submitMoneyP5(k, p, f), 502)
				if len(k.LawPay.Charges()) != 1 {
					t.Fatal("completed charge missing")
				}
				k.coreFees(enabled, 19700, 42900)
				k.want(submitMoneyP5(k, p, f), 200)
				k.want(submitMoneyP5(k, p, f), 200)
				rows := tr.observations()
				if len(rows) != 2 || rows[0].key != rows[1].key || rows[0].expected != 16300 || rows[1].expected != 16300 || rows[1].status != 200 {
					t.Fatal("core completed replay changed confirmed terms", rows)
				}
				if len(k.LawPay.Charges()) != 1 || k.payments() != 1 || k.Count(`SELECT count(*) FROM core.payments WHERE amount_cents=16300 AND status='completed'`) != 1 {
					t.Fatal("recovery charged again or changed recorded amount")
				}
			})
		}
	}
}
