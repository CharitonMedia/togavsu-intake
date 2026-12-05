package acceptance

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The core captures this client during fixture construction. The fault occurs
// only after the real signed provider request has approved and stored the charge.
// Return a deterministic read timeout instead of its answer, without introducing
// any duration, deadline or timeout setting into the test or production code.
type providerReadTimeout struct {
	fail     atomic.Bool
	failures atomic.Int32
}

func (f *providerReadTimeout) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "127.0.0.1" && host != "localhost" {
		return nil, fmt.Errorf("synthetic provider transport requires loopback")
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && r.Header.Get("X-Togavsu-Contract-Operation") == "authorize" && f.fail.Load() {
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		f.failures.Add(1)
		return nil, os.ErrDeadlineExceeded
	}
	return res, err
}
func cardFixTimeoutKit(t *testing.T, fault *providerReadTimeout) *kit {
	t.Helper()
	prior := http.DefaultClient
	client := *prior
	client.Transport = fault
	http.DefaultClient = &client
	defer func() { http.DefaultClient = prior }()
	return newKit(t)
}

func TestReviewCardFix1AmbiguousCore4xx(t *testing.T) {
	for _, channel := range []string{"public", "phone"} {
		for _, failure := range []string{"timeout", "invalid", "oversize"} {
			t.Run(channel+"/"+failure, func(t *testing.T) {
				fault := &providerReadTimeout{}
				k, p, lead, _, ctl, transport := reviewFixCardOnKit(t, cardFixTimeoutKit(t, fault))
				fault.fail.Store(failure == "timeout")
				switch failure {
				case "invalid":
					ctl.authorizeFault.Store("invalid")
				case "oversize":
					setting := k.Admin.Must(http.StatusOK, "GET", "/api/v1/settings/modules.contract_call_max_bytes", nil)
					maxBytes, err := strconv.Atoi(fmt.Sprint(setting.JSON["value"]))
					if err != nil || maxBytes <= 0 {
						t.Fatalf("contract size setting: %s", setting.Body)
					}
					ctl.authorizeFault.Store(strings.Repeat(" ", maxBytes+1))
				}
				key, owner := "public:"+lead, lead
				pay := func(token string) coretest.Resp {
					return p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token))
				}
				if channel == "phone" {
					in := phoneIn{key: "synthetic-fix1-ambiguous", email: k.email("fix1"), phone: k.phone(), method: "card"}
					in.date, in.clock = k.bookable(false)
					key, owner = in.key, in.key
					pay = func(token string) coretest.Resp { in.token = token; return k.postPhoneDuring(coretest.Staff, in) }
				}
				beforeM, beforeP := k.matters(), k.payments()
				result := k.want(pay(fakeCardToken(t)), http.StatusConflict)
				wantCoreStatus := http.StatusConflict
				if failure == "oversize" {
					wantCoreStatus = http.StatusRequestEntityTooLarge
				}
				if transport.authorizeStatus.Load() != int32(wantCoreStatus) {
					t.Fatalf("core authorize returned %d, want %d", transport.authorizeStatus.Load(), wantCoreStatus)
				}
				if k.code(result) != "payment_pending" || !strings.Contains(result.Body, "do not pay again") || strings.Contains(result.Body, "card failed") {
					t.Fatalf("ambiguous charge was not pending: %s", result.Body)
				}
				intent := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key)
				if k.Count(`SELECT count(*) FROM core.core_idempotency WHERE actor='module-processor/intake' AND idem_key=$1 AND status=202`, intent) != 1 ||
					k.moduleString(`SELECT result_json FROM card_intents WHERE workflow_key=$1`, key) != "" ||
					k.moduleCount(`SELECT count(*) FROM card_rejections WHERE workflow_key=$1`, key) != 0 ||
					k.moduleCount(`SELECT count(*) FROM card_declines WHERE workflow_key=$1`, key) != 0 ||
					k.matters() != beforeM || k.payments() != beforeP || ctl.processor.Charges() != 1 {
					t.Fatal("ambiguous response did not retain the pending charged intent")
				}
				if failure == "timeout" && fault.failures.Load() != 1 {
					t.Fatal("provider read timeout was not exercised")
				}
				if k.Count(`SELECT count(*) FROM core.notifications WHERE title='Card payment pending; intake is incomplete; staff review needed'`) == 0 ||
					k.Count(`SELECT count(*) FROM core.notifications WHERE title='Card could not be processed; review intake'`) != 0 ||
					k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, owner) != 1 {
					t.Fatal("pending attempt lost its hold or sent the wrong staff alert")
				}
				// Even a fresh card must recover this charge, first while recovery is
				// pending and then when the provider exposes its stored approval.
				freshCard := fakeCardToken(t)
				ctl.recoverPending.Store(true)
				k.want(pay(freshCard), http.StatusConflict)
				if transport.authorizations.Load() != 1 || transport.recoveries.Load() != 1 ||
					k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key) != intent {
					t.Fatal("fresh card rotated or authorized the pending intent")
				}
				ctl.recoverPending.Store(false)
				paid := k.want(pay(freshCard), http.StatusCreated)
				if transport.authorizations.Load() != 1 || transport.recoveries.Load() != 2 || ctl.processor.Charges() != 1 ||
					k.matters() != beforeM+1 || k.payments() != beforeP+1 || k.cardPayments(k.str(paid, "matter_id")) != 1 ||
					k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key) != intent {
					t.Fatal("recovery did not complete the original approval exactly once")
				}
				calls := ctl.processor.Calls()
				if len(calls) != 2 || calls[0].Operation != "authorize" || calls[1].Operation != "recover" || calls[0].IntentID != calls[1].IntentID {
					t.Fatalf("unexpected verified provider calls: %+v", calls)
				}
				k.want(pay(freshCard), http.StatusOK)
				if ctl.processor.Charges() != 1 || k.payments() != beforeP+1 {
					t.Fatal("completion replay duplicated payment")
				}
			})
		}
	}
}
