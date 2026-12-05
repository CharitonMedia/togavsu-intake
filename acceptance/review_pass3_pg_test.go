package acceptance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Both channels traverse the real kit broker and Postgres. Lose the response
// after the new token has been bound and sent, leaving Intake's result empty.
func TestReviewPass3CurrentIntentRecovery(t *testing.T) {
	for _, channel := range []string{"public", "phone"} {
		for _, outcome := range []string{"approved", "approved core response lost", "pending", "missing", "unchanged decline"} {
			t.Run(channel+"/"+outcome, func(t *testing.T) {
				k, p, lead, _, ctl, transport := reviewFixCard(t)
				a, b := fakeCardToken(t), fakeCardToken(t)
				key, owner := "public:"+lead, lead
				pay := func(token string) coretest.Resp {
					return p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token))
				}
				if channel == "phone" {
					in := phoneIn{key: "synthetic-pass3-current-intent", email: k.email("pass3"), phone: k.phone(), method: "card"}
					in.date, in.clock = k.bookable(false)
					key, owner = in.key, in.key
					pay = func(token string) coretest.Resp { in.token = token; return k.postPhoneDuring(coretest.Staff, in) }
				}
				ctl.processor.DeclineNext("card_declined")
				beforeM, beforeP := k.matters(), k.payments()
				k.want(pay(a), http.StatusPaymentRequired)
				oldIntent := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key)
				if outcome == "unchanged decline" {
					calls, recoveries, auth := len(ctl.processor.Calls()), transport.recoveries.Load(), transport.authorizations.Load()
					k.want(pay(a), http.StatusPaymentRequired)
					if len(ctl.processor.Calls()) != calls || transport.recoveries.Load() != recoveries || transport.authorizations.Load() != auth || k.matters() != beforeM || k.payments() != beforeP {
						t.Fatal("same-intent stored decline called core/provider or wrote financial records")
					}
					return
				}
				// Drop the core response too: the kit converts a lost provider
				// response to a pending receipt, which Intake must not store here.
				if outcome != "approved core response lost" {
					ctl.processor.LoseNextApprovalResponse()
				}
				transport.loseAuthorize.Store(true)
				k.want(pay(b), http.StatusBadGateway)
				current := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key)
				stored := k.moduleString(`SELECT result_json FROM card_intents WHERE workflow_key=$1`, key)
				bound := k.moduleCount(`SELECT count(*) FROM card_tokens WHERE workflow_key=$1`, key)
				if current == oldIntent || stored != "" || bound != 1 || ctl.processor.Charges() != 1 {
					t.Fatalf("fault did not leave an unknown rotated intent: rotated=%t empty=%t bound=%d charges=%d", current != oldIntent, stored == "", bound, ctl.processor.Charges())
				}
				if k.moduleCount(`SELECT count(*) FROM intake_calls WHERE idempotency_key=$1 AND payment_decline_json<>''`, key) != 0 {
					t.Fatal("rotated intent still has a terminal staff decline")
				}
				ctl.recoverPending.Store(outcome == "pending")
				ctl.recoverMissing.Store(outcome == "missing")
				beforeAuth, beforeRecover := transport.authorizations.Load(), transport.recoveries.Load()
				// Remove the first failed request's notice: this replay must alert too.
				if _, err := k.ModuleDB("intake").Exec(`DELETE FROM outage_alerts`); err != nil {
					t.Fatal(err)
				}
				notices := k.Count(`SELECT count(*) FROM core.notifications`)
				replay := pay(a)
				if strings.HasPrefix(outcome, "approved") {
					k.want(replay, http.StatusCreated)
					if k.matters() != beforeM+1 || k.payments() != beforeP+1 || k.cardPayments(k.str(replay, "matter_id")) != 1 {
						t.Fatal("recovered approval did not finish with exactly one payment")
					}
				} else {
					k.want(replay, http.StatusConflict)
					if k.code(replay) != "payment_pending" || !strings.Contains(replay.Body, "do not pay again") || k.matters() != beforeM || k.payments() != beforeP {
						t.Fatalf("unknown current intent did not stay pending: %s", replay.Body)
					}
					if k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, owner) != 1 || k.moduleCount(`SELECT count(*) FROM card_declines WHERE workflow_key=$1`, key) != 1 || k.moduleCount(`SELECT count(*) FROM intake_calls WHERE idempotency_key=$1 AND payment_decline_json<>''`, key) != 0 {
						t.Fatal("pending recovery released its hold or recorded a decline")
					}
					if k.Count(`SELECT count(*) FROM core.notifications`) <= notices {
						t.Fatal("bound pending intent did not alert staff")
					}
					ctl.recoverPending.Store(false)
					ctl.recoverMissing.Store(false)
					paid := k.want(pay(a), http.StatusCreated)
					if k.cardPayments(k.str(paid, "matter_id")) != 1 || k.payments() != beforeP+1 {
						t.Fatal("pending continuation did not subsequently complete exactly once")
					}
				}
				if transport.authorizations.Load() != beforeAuth || transport.recoveries.Load() <= beforeRecover || ctl.processor.Charges() != 1 || k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key) != current {
					t.Fatal("old token replay changed or authorized the current intent")
				}
				k.want(pay(a), http.StatusOK)
				if ctl.processor.Charges() != 1 || k.payments() != beforeP+1 {
					t.Fatal("completion replay duplicated charge/payment")
				}
			})
		}
	}
}

// A decline discovered by recovery must enter history before rotation. Even if
// its original response was lost, its token can never authorize another intent.
func TestReviewPass3RecoveredDeclineHistory(t *testing.T) {
	for _, channel := range []string{"public", "phone"} {
		t.Run(channel, func(t *testing.T) {
			k, p, lead, _, ctl, transport := reviewFixCard(t)
			key := "public:" + lead
			pay := func(token string) coretest.Resp {
				return p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token))
			}
			if channel == "phone" {
				in := phoneIn{key: "synthetic-pass3-decline-history", email: k.email("history"), phone: k.phone(), method: "card"}
				in.date, in.clock = k.bookable(false)
				key = in.key
				pay = func(token string) coretest.Resp { in.token = token; return k.postPhoneDuring(coretest.Staff, in) }
			}
			a, b, c := fakeCardToken(t), fakeCardToken(t), fakeCardToken(t)
			ctl.processor.DeclineNext("card_declined")
			k.want(pay(a), http.StatusPaymentRequired)
			ctl.processor.DeclineNext("card_declined")
			transport.loseAuthorize.Store(true)
			k.want(pay(b), http.StatusBadGateway)
			lostIntent := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key)
			ctl.processor.DeclineNext("card_declined")
			k.want(pay(c), http.StatusPaymentRequired)
			if k.moduleCount(`SELECT count(*) FROM card_declines WHERE workflow_key=$1`, key) != 3 || k.moduleCount(`SELECT count(*) FROM card_declines WHERE intent_id=$1`, lostIntent) != 1 {
				t.Fatal("rotation failed to preserve the recovered decline")
			}
			current := k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key)
			auth, recoveries := transport.authorizations.Load(), transport.recoveries.Load()
			k.want(pay(b), http.StatusPaymentRequired)
			if transport.authorizations.Load() != auth || transport.recoveries.Load() != recoveries+1 || ctl.processor.Charges() != 0 || k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key) != current {
				t.Fatal("previously bound token reauthorized instead of recovering the current decline")
			}
		})
	}
}
