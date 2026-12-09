package acceptance

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The transport fails before the real core records a payment. It never replaces
// the processor or core's recording logic, and refuses outside hosts.
type reviewFixTransport struct {
	failRecord      atomic.Bool
	loseAuthorize   atomic.Bool
	failContact     atomic.Bool
	failCompletion  atomic.Bool
	loseEvent       atomic.Bool
	authorizeBearer atomic.Value // optional synthetic narrow bearer, used only at authorize
	authorizations  atomic.Int32
	recoveries      atomic.Int32
	authorizeStatus atomic.Int32
}

func (f *reviewFixTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic core transport requires localhost")
	}
	switch r.URL.Path {
	case "/api/v1/modules/contracts/processor.payment.v1/authorize":
		f.authorizations.Add(1)
		if bearer, ok := f.authorizeBearer.Load().(string); ok && bearer != "" {
			r = r.Clone(r.Context())
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
	case "/api/v1/modules/contracts/processor.payment.v1/recover":
		f.recoveries.Add(1)
	case "/api/v1/modules/contracts/processor.payment.v1/record":
		if f.failRecord.Load() {
			return nil, errors.New("synthetic record outage")
		}
	case "/api/v1/events":
		if f.failCompletion.Load() {
			return nil, errors.New("synthetic completion outage")
		}
	case "/api/v1/contacts":
		if r.Method == http.MethodPost && f.failContact.Load() {
			return nil, errors.New("synthetic contact outage")
		}
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && r.URL.Path == "/api/v1/modules/contracts/processor.payment.v1/authorize" {
		f.authorizeStatus.Store(int32(res.StatusCode))
	}
	if err == nil && r.URL.Path == "/api/v1/modules/contracts/processor.payment.v1/authorize" && f.loseAuthorize.CompareAndSwap(true, false) {
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, errors.New("synthetic lost authorization response")
	}
	if err == nil && r.URL.Path == "/api/v1/calendar-events" && r.Method == http.MethodPost && res.StatusCode == http.StatusCreated && f.loseEvent.CompareAndSwap(true, false) {
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, errors.New("synthetic lost calendar response")
	}
	return res, err
}
func reviewFixCard(t *testing.T) (*kit, *pub, string, string, *payCtl, *reviewFixTransport) {
	t.Helper()
	return reviewFixCardOnKit(t, newKit(t))
}

func reviewFixCardOnKit(t *testing.T, k *kit) (*kit, *pub, string, string, *payCtl, *reviewFixTransport) {
	t.Helper()
	transport := &reviewFixTransport{}
	k.coreHTTP = &http.Client{Transport: transport}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	p := k.public("SyntheticReviewFix/2026")
	p.start()
	lead := k.str(k.want(p.lead(k.email("review-fix"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	start := k.publicBook(p, lead)
	return k, p, lead, start, ctl, transport
}
func reviewFixPay(p *pub, lead, token string) map[string]any {
	return map[string]any{"step_token": p.tok, "lead_id": lead, "method": "card", "payment_token": token, "amount_cents": feeCents}
}
func TestReviewFixApprovedRebooking(t *testing.T) {
	for _, fail := range []string{"record", "contact"} {
		t.Run(fail, func(t *testing.T) {
			k, p, lead, start, ctl, transport := reviewFixCard(t)
			transport.failRecord.Store(fail == "record")
			transport.failContact.Store(fail == "contact")
			token := fakeCardToken(t)
			beforeP := k.payments()
			k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusConflict)
			intent := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, "public:"+lead)
			if ctl.processor.Charges() != 1 || k.payments() != beforeP {
				t.Fatal("outage did not leave one approved, unrecorded receipt")
			}
			if k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE '%approved%'`) == 0 {
				t.Error("stuck approved continuation did not notify staff")
			}
			if k.moduleCount(`SELECT count(*) FROM card_attempts WHERE lead_id=$1 AND succeeded_at IS NOT NULL`, lead) != 0 {
				t.Error("unfinished intake counted as successful payment")
			}
			// Expire the hold, then let another real calendar event take its interval.
			if _, err := k.ModuleDB("intake").Exec(`UPDATE slot_holds SET expires_at=now()-interval '1 minute' WHERE owner=$1`, lead); err != nil {
				t.Fatal(err)
			}
			k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic occupied consult", "kind": "block", "starts_at": start, "ends_at": mustTime(start).Add(30 * time.Minute).Format(time.RFC3339)})
			transport.failRecord.Store(false)
			transport.failContact.Store(false)
			refused := p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, ""))
			k.want(refused, http.StatusConflict)
			if k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 0 || k.payments() != beforeP {
				t.Fatal("taken-slot retry recorded a payment or booking")
			}
			k.setCoreFee(25000)
			replacement := k.publicBook(p, lead)
			if replacement == start {
				t.Fatal("selected occupied slot")
			}
			paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
			if paid.JSON["paid"] != true || ctl.processor.Charges() != 1 || transport.authorizations.Load() != 1 || k.payments() != beforeP+1 || k.cardPayments(k.str(paid, "matter_id")) != 1 {
				t.Fatalf("rebooking did not reuse approval: %s", paid.Body)
			}
			if got := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, "public:"+lead); got != intent {
				t.Fatal("approved intent changed")
			}
			if k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1 AND starts_at=$2`, lead, mustTime(replacement)) != 1 {
				t.Fatal("replacement booking missing")
			}
			k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusOK)
			if ctl.processor.Charges() != 1 || k.payments() != beforeP+1 {
				t.Fatal("replay charged or recorded twice")
			}
		})
	}
}
func TestReviewFixDeclineThenNewToken(t *testing.T) {
	k, p, lead, _, ctl, transport := reviewFixCard(t)
	ctl.processor.DeclineNext("card_declined")
	declined := fakeCardToken(t)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, declined)), http.StatusPaymentRequired)
	original := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, "public:"+lead)
	k.setCoreFee(25000)
	// A declined authorization can also change its slot before using a new card.
	k.publicBook(p, lead)
	changed := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
	if changed.JSON["code"] != "consult_fee_changed" || ctl.processor.Charges() != 0 || transport.authorizations.Load() != 1 {
		t.Fatal("changed fee was not refused before another authorization")
	}
	current := reviewFixPay(p, lead, fakeCardToken(t))
	current["amount_cents"] = 25000
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", current), http.StatusCreated)
	if ctl.processor.Charges() != 1 || transport.authorizations.Load() != 2 || k.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND method='card' AND source=$2 AND amount_cents=25000`, k.str(paid, "matter_id"), payProcID) != 1 {
		t.Fatal("new token failed to authorize once at reviewed fee")
	}
	if k.moduleString(`SELECT amount_cents::text FROM card_intents WHERE workflow_key=$1`, "public:"+lead) != "25000" {
		t.Fatal("retry did not use the current consultation fee")
	}
	if k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, "public:"+lead) == original {
		t.Fatal("declined intent was not rotated")
	}
	staff := k.want(k.do(coretest.Staff, "GET", "/api/home", "", nil), http.StatusOK)
	if !strings.Contains(staff.Body, `"declined_attempts":1`) {
		t.Fatalf("staff cannot see decline history: %s", staff.Body)
	}
	k.want(p.do("POST", "/p/intake/api/public/pay", current), http.StatusOK)
	if ctl.processor.Charges() != 1 || transport.authorizations.Load() != 2 {
		t.Fatal("replay authorized a second charge")
	}
}
func TestReviewFixDeclinedTokenReplay(t *testing.T) {
	k, p, lead, _, ctl, transport := reviewFixCard(t)
	ctl.processor.DeclineNext("card_declined")
	token := fakeCardToken(t)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusPaymentRequired)
	before := transport.authorizations.Load() + transport.recoveries.Load()
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusPaymentRequired)
	if transport.authorizations.Load()+transport.recoveries.Load() != before || ctl.processor.Charges() != 0 {
		t.Fatal("declined token replay called processor broker")
	}
}

func TestReviewFixMissingTokenThenDeclinedReplay(t *testing.T) {
	k, p, lead, _, ctl, transport := reviewFixCard(t)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusUnprocessableEntity)
	ctl.processor.DeclineNext("card_declined")
	token := fakeCardToken(t)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusPaymentRequired)
	before := transport.authorizations.Load() + transport.recoveries.Load()
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusPaymentRequired)
	if transport.authorizations.Load()+transport.recoveries.Load() != before {
		t.Fatal("missing initial token broke declined replay")
	}
	// Rotation retains the first decline, including replay after a second decline.
	ctl.processor.DeclineNext("card_declined")
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusPaymentRequired)
	beforeAuth, beforeRecover := transport.authorizations.Load(), transport.recoveries.Load()
	current := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, "public:"+lead)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusPaymentRequired)
	if transport.authorizations.Load() != beforeAuth || transport.recoveries.Load() != beforeRecover+1 || ctl.processor.Charges() != 0 || k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, "public:"+lead) != current {
		t.Fatal("old declined token did not recover the current decline without authorization")
	}
}
func TestReviewFixResumeConfirmedBooking(t *testing.T) {
	k, p, lead, _, ctl, transport := reviewFixCard(t)
	transport.failCompletion.Store(true)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
	if k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 {
		t.Fatal("failure did not follow confirmed booking")
	}
	transport.failCompletion.Store(false)
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
	if paid.JSON["paid"] != true || ctl.processor.Charges() != 1 || k.cardPayments(k.str(paid, "matter_id")) != 1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 {
		t.Fatal("availability recheck blocked or duplicated its own confirmed booking")
	}
}
