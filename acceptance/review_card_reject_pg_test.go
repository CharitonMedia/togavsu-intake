package acceptance

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The real pinned broker rejects this bearer before calling the processor.
func TestReviewCardCoreRejection(t *testing.T) {
	for _, channel := range []string{"public", "phone"} {
		t.Run(channel, func(t *testing.T) {
			k, p, lead, _, ctl, transport := reviewFixCard(t)
			narrow := k.Admin.Must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{
				"name": "Synthetic rejected card bearer", "module_id": "intake", "scopes": []string{"contracts:call"},
				"approved_scopes": []string{"contracts:call", "payments:write"},
			})
			transport.authorizeBearer.Store(k.str(narrow, "secret"))
			key, owner := "public:"+lead, lead
			pay := func(token string) coretest.Resp {
				return p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token))
			}
			if channel == "phone" {
				in := phoneIn{key: "synthetic-card-rejection", email: k.email("reject"), phone: k.phone(), method: "card"}
				in.date, in.clock = k.bookable(false)
				key, owner = in.key, in.key
				pay = func(token string) coretest.Resp { in.token = token; return k.postPhoneDuring(coretest.Staff, in) }
			}
			beforeM, beforeP := k.matters(), k.payments()
			token := fakeCardToken(t)
			res := k.want(pay(token), http.StatusPaymentRequired)
			if k.code(res) != "card_rejected" || !strings.Contains(res.Body, "could not be processed") || !strings.Contains(res.Body, "fresh card") {
				t.Fatal(res.Body)
			}
			intent := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key)
			if len(ctl.processor.Calls()) != 0 || k.matters() != beforeM || k.payments() != beforeP || k.moduleCount(`SELECT count(*) FROM card_rejections WHERE intent_id=$1 AND code='scope_denied'`, intent) != 1 {
				t.Fatal("core refusal was not recorded as an uncharged failed attempt")
			}
			if k.moduleString(`SELECT result_json FROM card_intents WHERE workflow_key=$1`, key) != "" || k.moduleCount(`SELECT count(*) FROM card_declines WHERE workflow_key=$1`, key) != 0 {
				t.Fatal("core refusal fabricated a processor receipt")
			}
			wantHold := 1
			if channel == "phone" {
				wantHold = 0
			}
			if k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, owner) != wantHold {
				t.Fatal("rejection changed channel hold policy")
			}
			notices := k.Count(`SELECT count(*) FROM core.notifications WHERE title='Card could not be processed; review intake'`)
			if notices == 0 {
				t.Fatal("missing staff rejection notice")
			}
			for _, retry := range []string{token, ""} {
				k.want(pay(retry), http.StatusPaymentRequired)
			}
			if transport.authorizations.Load() != 1 || transport.recoveries.Load() != 0 || k.Count(`SELECT count(*) FROM core.notifications WHERE title='Card could not be processed; review intake'`) != notices {
				t.Fatal("terminal rejection retried core or duplicated notices")
			}
			if channel == "public" {
				path := "/api/leads/" + lead + "/resolve"
				home := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
				if !strings.Contains(home.Body, path) || !strings.Contains(home.Body, "could not be processed") {
					t.Fatal("rejection has no plain staff status or resolve form")
				}
				k.want(k.do(coretest.ClientRole, "POST", path, "", nil), http.StatusForbidden)
				form := url.Values{"context": {html.UnescapeString(hiddenValue(home.Body, "context"))}, "csrf": {html.UnescapeString(hiddenValue(home.Body, "csrf"))}}
				req, err := http.NewRequest(http.MethodPost, k.URL+"/m/intake"+path, strings.NewReader(form.Encode()))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				response, err := k.Staff.HTTP.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(response.Body)
				response.Body.Close()
				if err != nil || response.StatusCode != http.StatusOK {
					t.Fatalf("resolve form: %v %d %s", err, response.StatusCode, raw)
				}
				if k.moduleCount(`SELECT count(*) FROM approval_resolutions WHERE lead_id=$1 AND resolved_by=$2`, lead, k.Staff.ID) != 1 {
					t.Fatal("resolution missing staff attribution")
				}
				home = k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
				if strings.Contains(home.Body, path) {
					t.Fatal("resolved rejection still offers resolution")
				}
				k.want(pay(token), http.StatusPaymentRequired)
				// Rebooking remains available after the terminal failure.
				k.publicBook(p, lead)
			}
			transport.authorizeBearer.Store("")
			paid := k.want(pay(fakeCardToken(t)), http.StatusCreated)
			if k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key) == intent || transport.authorizations.Load() != 2 || ctl.processor.Charges() != 1 || k.payments() != beforeP+1 || k.matters() != beforeM+1 || k.cardPayments(k.str(paid, "matter_id")) != 1 {
				t.Fatal("fresh card did not rotate rejection and finish exactly once")
			}
			k.want(pay(token), http.StatusOK)
			if ctl.processor.Charges() != 1 || k.payments() != beforeP+1 {
				t.Fatal("old rejected token duplicated completion")
			}
		})
	}
}

func TestReviewCardDeclineRecoveryMissing(t *testing.T) {
	for _, channel := range []string{"public", "phone"} {
		t.Run(channel, func(t *testing.T) {
			k, p, lead, _, ctl, _ := reviewFixCard(t)
			key := "public:" + lead
			pay := func(token string) coretest.Resp {
				return p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token))
			}
			if channel == "phone" {
				in := phoneIn{key: "synthetic-decline-recover-missing", email: k.email("missing"), phone: k.phone(), method: "card"}
				in.date, in.clock = k.bookable(false)
				key = in.key
				pay = func(token string) coretest.Resp { in.token = token; return k.postPhoneDuring(coretest.Staff, in) }
			}
			a, b := fakeCardToken(t), fakeCardToken(t)
			ctl.processor.DeclineNext("card_declined")
			k.want(pay(a), http.StatusPaymentRequired)
			ctl.processor.DeclineNext("card_declined")
			k.want(pay(b), http.StatusPaymentRequired)
			stored := k.moduleString(`SELECT result_json FROM card_intents WHERE workflow_key=$1`, key)
			// Simulate a broker-level recover not_found after the confirmed decline.
			// A provider 404 would be converted by the broker to a pending receipt.
			transport := &missingRecoverTransport{base: k.coreHTTP.Transport}
			k.coreHTTP.Transport = transport
			notices := k.Count(`SELECT count(*) FROM core.notifications`)
			res := k.want(pay(a), http.StatusPaymentRequired)
			if k.code(res) != "card_declined" || k.moduleString(`SELECT result_json FROM card_intents WHERE workflow_key=$1`, key) != stored || k.Count(`SELECT count(*) FROM core.notifications`) != notices {
				t.Fatal("missing recovery erased decline or raised pending alert")
			}
			if channel == "public" {
				k.publicBook(p, lead)
			}
			paid := k.want(pay(fakeCardToken(t)), http.StatusCreated)
			if ctl.processor.Charges() != 1 || k.cardPayments(k.str(paid, "matter_id")) != 1 {
				t.Fatal("fresh token could not continue confirmed decline after 404")
			}
		})
	}
}

type missingRecoverTransport struct{ base http.RoundTripper }

func (f *missingRecoverTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return (&reviewFixTransport{}).RoundTrip(r)
	}
	if strings.HasSuffix(r.URL.Path, "/processor.payment.v1/recover") {
		return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"not_found"}`)), Request: r}, nil
	}
	return f.base.RoundTrip(r)
}

func TestReviewCardStaffDeclineDoesNotHold(t *testing.T) {
	k, _, _, _, ctl, transport := reviewFixCard(t)
	in := phoneIn{key: "synthetic-decline-no-hold", email: k.email("no-hold"), phone: k.phone(), method: "card", token: fakeCardToken(t)}
	in.date, in.clock = k.bookable(false)
	ctl.processor.DeclineNext("card_declined")
	k.want(k.postPhoneDuring(coretest.Staff, in), http.StatusPaymentRequired)
	auth, recoveries := transport.authorizations.Load(), transport.recoveries.Load()
	// A new hold would fail before returning the already-known decline.
	restore := failPass2Table(t, k, "slot_holds", "INSERT")
	defer restore()
	for _, token := range []string{in.token, ""} {
		in.token = token
		res := k.want(k.postPhoneDuring(coretest.Staff, in), http.StatusPaymentRequired)
		if k.code(res) != "card_declined" {
			t.Fatal(res.Body)
		}
	}
	if transport.authorizations.Load() != auth || transport.recoveries.Load() != recoveries || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, in.key) != 0 || ctl.processor.Charges() != 0 {
		t.Fatal("same-token decline retried core or held slot")
	}
}
