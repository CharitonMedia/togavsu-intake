package acceptance

import (
	"errors"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// Exercise a viewerless browser through the real public proxy and processor
// broker. Only the kit's loopback processor authorizes; core records the receipt.
func TestReviewPublicCardRecording(t *testing.T) {
	for _, outcome := range []string{"approved", "declined", "lost approval", "without payment reads", "lost record response", "parallel submit"} {
		t.Run(outcome, func(t *testing.T) {
			k := newKit(t)
			if outcome == "lost record response" {
				k.coreHTTP = &http.Client{Transport: &lostRecordResponse{}}
			}
			k.Install(k.signed)
			if outcome == "without payment reads" {
				k.want(k.decide("payments:read"), http.StatusOK)
			} else {
				k.ApproveAll("intake")
			}
			k.firm()
			k.enablePublic()
			ctl := &payCtl{}
			k.installProcessor(ctl)
			p := k.public("SyntheticPublicCard/2026")
			p.start()
			lead := k.str(k.want(p.lead(k.email("public-card"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
			k.publicBook(p, lead)
			beforeM, beforeP := k.matters(), k.payments()
			token := fakeCardToken(t)
			body := map[string]any{"step_token": p.tok, "lead_id": lead, "method": "card", "payment_token": token, "amount_cents": feeCents}
			body["amount_cents"] = 1
			k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusUnprocessableEntity)
			if ctl.processor.Charges() != 0 || k.matters() != beforeM {
				t.Fatal("changed amount reached processor or created matter")
			}
			body["amount_cents"] = feeCents
			switch outcome {
			case "declined":
				ctl.processor.DeclineNext("card_declined")
			case "lost approval":
				ctl.processor.LoseNextApprovalResponse()
			}
			var res coretest.Resp
			if outcome == "parallel submit" {
				body["csrf"] = p.moduleCSRF
				headers := []string{"User-Agent", p.ua, modulekit.PublicCSRFHeader, p.csrf()}
				results := make(chan coretest.Resp, 2)
				for i := 0; i < 2; i++ {
					go func() { results <- p.cl.Do("POST", "/p/intake/api/public/pay", body, headers...) }()
				}
				for i := 0; i < 2; i++ {
					r := <-results
					if r.Code == http.StatusCreated {
						res = r
					} else if r.Code != http.StatusOK && r.Code != http.StatusConflict {
						t.Fatalf("parallel submit: %d %s", r.Code, r.Body)
					}
				}
			} else {
				res = p.do("POST", "/p/intake/api/public/pay", body)
			}
			if outcome == "declined" {
				k.want(res, http.StatusPaymentRequired)
				k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusPaymentRequired)
				if k.matters() != beforeM || k.payments() != beforeP || ctl.processor.Charges() != 0 {
					t.Fatal("decline created matter/payment or charged")
				}
				if k.moduleCount(`SELECT count(*) FROM card_intents WHERE workflow_key=$1 AND result_json LIKE '%declined%'`, "public:"+lead) != 1 {
					t.Fatal("decline was not recorded")
				}
				return
			}
			if outcome == "lost approval" {
				k.want(res, http.StatusConflict)
				if k.matters() != beforeM || k.payments() != beforeP || ctl.processor.Charges() != 1 {
					t.Fatal("ambiguous approval continued intake or charged twice")
				}
				k.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/intake/disable", nil)
				k.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/intake/enable", nil)
				k.setSetting("consult_fees_json", `{"`+k.PracticeArea+`":25000}`)
				delete(body, "payment_token")
				res = p.do("POST", "/p/intake/api/public/pay", body)
			}
			if outcome == "lost record response" {
				k.want(res, http.StatusConflict)
				if k.code(res) != "payment_continuation_pending" || !strings.Contains(res.Body, "do not pay again") || k.matters() != beforeM+1 || k.payments() != beforeP+1 || ctl.processor.Charges() != 1 {
					t.Fatalf("record response loss: %s", res.Body)
				}
				k.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/intake/disable", nil)
				k.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/intake/enable", nil)
				delete(body, "payment_token")
				res = p.do("POST", "/p/intake/api/public/pay", body)
			}
			k.want(res, http.StatusCreated)
			matter := k.str(res, "matter_id")
			if res.JSON["paid"] != true || k.cardPayments(matter) != 1 || k.matters() != beforeM+1 || k.payments() != beforeP+1 || ctl.processor.Charges() != 1 {
				t.Fatalf("public paid continuation: %s", res.Body)
			}
			// Use the kit's real receipt continuation helper to prove record replay
			// is the same payment, and that its target cannot be changed.
			request := modulekit.ProcessorPaymentRecord{IntentID: k.moduleString(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, "public:"+lead), ContactID: modulekit.ID(k.str(res, "contact_id")), MatterID: modulekit.ID(matter)}
			recorded := k.want(k.RecordProcessorPayment("intake", request), http.StatusOK)
			if k.str(recorded, "id") != k.str(res, "payment_id") {
				t.Fatal("receipt replay returned a different payment")
			}
			request.MatterID = modulekit.ID(k.Open)
			k.want(k.RecordProcessorPayment("intake", request), http.StatusConflict)
			for i := 0; i < 2; i++ {
				k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusOK)
			}
			if k.matters() != beforeM+1 || k.payments() != beforeP+1 || ctl.processor.Charges() != 1 {
				t.Fatal("replay duplicated public card intake")
			}
			if strings.Contains(k.logs.String(), token) || strings.Contains(k.moduleString(`SELECT result_json FROM card_intents WHERE workflow_key=$1`, "public:"+lead), token) {
				t.Fatal("hosted token leaked")
			}
			if ctl.grants != 0 {
				t.Fatal("public recording used viewer/task initialization")
			}
		})
	}
}

// Drop one successful real record response. The core has committed the payment;
// this fixture only simulates transport loss and never implements recording.
type lostRecordResponse struct{ dropped atomic.Bool }

func (l *lostRecordResponse) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "127.0.0.1" && host != "localhost" {
		return nil, errors.New("synthetic core transport requires localhost")
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && r.URL.Path == "/api/v1/modules/contracts/processor.payment.v1/record" && res.StatusCode == http.StatusOK && l.dropped.CompareAndSwap(false, true) {
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, errors.New("synthetic lost record response")
	}
	return res, err
}
