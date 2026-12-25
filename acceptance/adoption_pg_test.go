package acceptance

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// lostAnswer loses the answer to one keyed request. The real core commits the write;
// Intake sees an outage instead of the result.
type lostAnswer struct {
	key   string
	armed atomic.Bool
	lost  atomic.Int32
}

func (f *lostAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && r.Header.Get("Idempotency-Key") == f.key && resp.StatusCode < http.StatusBadRequest && f.armed.CompareAndSwap(true, false) {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		f.lost.Add(1)
		return pass4Response(r, http.StatusServiceUnavailable), nil
	}
	return resp, err
}

// adoptionKit is a firm with a consultation fee and a card processor, whose Intake
// loses the answer to the request sent under lose.
func adoptionKit(t *testing.T, lose string) (*kit, *lostAnswer, *payCtl) {
	t.Helper()
	k := newKit(t)
	fault := &lostAnswer{key: lose}
	fault.armed.Store(true)
	k.coreHTTP = &http.Client{Transport: fault}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.setFee()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	return k, fault, ctl
}

type adoptionCounts struct{ contacts, matters, events, payments int }

func (k *kit) adoptionCounts() adoptionCounts {
	return adoptionCounts{k.Count(`SELECT count(*) FROM core.contacts`), k.matters(), k.events(), k.payments()}
}

// phoneAs posts the phone intake as who while the processor's grants are delivered.
func (k *kit) phoneAs(who string, body map[string]any) coretest.Resp {
	k.t.Helper()
	var r coretest.Resp
	k.whileRunning(func() { r = k.do(who, "POST", "/api/phone-intake", "", body) })
	return r
}

// startLostIntake has the staff member take a card-paid call that stops when an answer
// is lost. The card is approved and charged once; the intake is unfinished.
func startLostIntake(t *testing.T, k *kit, fault *lostAnswer, ctl *payCtl, key string) map[string]any {
	t.Helper()
	body := k.phoneBody(phoneIn{key: key, email: k.email("handover"), phone: k.phone(), method: "card", token: fakeCardToken(t), notes: "Synthetic call note."})
	first := k.want(k.phoneAs(coretest.Staff, body), http.StatusConflict)
	if k.code(first) != "payment_continuation_pending" || fault.lost.Load() != 1 || ctl.processor.Charges() != 1 {
		t.Fatalf("the intake did not stop on the lost answer with one charge: lost=%d charges=%d %s", fault.lost.Load(), ctl.processor.Charges(), first.Body)
	}
	if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Staff.ID {
		t.Fatal("the unfinished intake does not belong to the staff member who started it")
	}
	// The retry sends no card details: the approval is already saved.
	body["payment"].(map[string]any)["token"] = ""
	return body
}

// wantOneOfEach checks the finished intake: one contact, one matter, one event, one
// payment and one charge, however many times its requests were sent.
func wantOneOfEach(t *testing.T, k *kit, ctl *payCtl, before adoptionCounts, done coretest.Resp) {
	t.Helper()
	matter := k.str(done, "matter_id")
	got := k.adoptionCounts()
	want := adoptionCounts{before.contacts + 1, before.matters + 1, before.events + 1, before.payments + 1}
	if got != want {
		t.Fatalf("records after the hand-over: %+v, want %+v: %s", got, want, done.Body)
	}
	if matter == "" || k.cardPayments(matter) != 1 || k.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1`, matter) != 1 ||
		k.Count(`SELECT count(*) FROM core.calendar_events WHERE matter_id=$1`, matter) != 1 || ctl.processor.Charges() != 1 {
		t.Fatalf("the matter does not have one payment, one event and one charge: charges=%d %s", ctl.processor.Charges(), done.Body)
	}
}

func (k *kit) adoptions(key, from, to string) int {
	return k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1 AND from_principal=$2 AND to_principal=$3 AND adopted_at IS NOT NULL`, key, "user:"+from, "user:"+to)
}

// Each kind of record a staff phone intake writes before it can stop. The answer to
// that write is lost, and a different staff member finishes the intake against the
// real core. A lost portal access answer is not here: Intake finishes that intake
// without the portal account, so there is nothing unfinished to hand over.
func TestAdoptUnfinishedIntakeAfterEachLostWrite(t *testing.T) {
	for _, step := range []string{"contact", "phone", "email", "matter", "party", "processor-recording", "event", "note", "timeline", "conflict:0"} {
		t.Run(step, func(t *testing.T) {
			key := "synthetic-handover-" + strings.ReplaceAll(step, ":", "-")
			k, fault, ctl := adoptionKit(t, key+":"+step)
			before := k.adoptionCounts()
			body := startLostIntake(t, k, fault, ctl, key)
			if k.moduleCount(`SELECT count(*) FROM retry_requests WHERE principal=$1 AND idempotency_key=$2`, "user:"+k.Staff.ID, key+":"+step) != 1 {
				t.Fatal("the request whose answer was lost was not saved")
			}

			done := k.want(k.phoneAs(coretest.Attorney, body), http.StatusCreated)
			wantOneOfEach(t, k, ctl, before, done)
			if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Attorney.ID || k.adoptions(key, k.Staff.ID, k.Attorney.ID) != 1 ||
				k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 1 {
				t.Fatal("the hand-over was not saved with one audit row")
			}
			if k.moduleCount(`SELECT count(*) FROM adoption_attempts WHERE workflow_key=$1`, key) != 0 {
				t.Fatal("a finished hand-over left its attempt behind")
			}
			// The saved request rows moved with the owner in the same transaction.
			if k.moduleCount(`SELECT count(*) FROM retry_requests WHERE principal=$1 AND left(idempotency_key,length($2)+1)=$2 || ':'`, "user:"+k.Staff.ID, key) != 0 ||
				k.moduleCount(`SELECT count(*) FROM retry_requests WHERE principal=$1 AND idempotency_key=$2`, "user:"+k.Attorney.ID, key+":"+step) != 1 {
				t.Fatal("the saved requests did not move to the new owner")
			}

			again := k.want(k.phoneAs(coretest.Attorney, body), http.StatusOK)
			if k.str(again, "matter_id") != k.str(done, "matter_id") {
				t.Fatalf("the repeat returned another matter: %s", again.Body)
			}
			wantOneOfEach(t, k, ctl, before, again)
			if k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 1 {
				t.Fatal("the repeat was audited as another hand-over")
			}
		})
	}
}

// Intake stops after core agreed to the hand-over and before Intake saved it. Core's
// requests now belong to the attorney while Intake still names the staff member.
// Whoever tries next finishes the job: the attorney repeats the hand-over, the staff
// member who started it takes the requests back, or a third person takes them from the
// attorney.
func TestAdoptionFinishesAfterIntakeStopsBeforeItsSave(t *testing.T) {
	for _, finisher := range []string{coretest.Attorney, coretest.Staff, coretest.Admin} {
		t.Run(finisher, func(t *testing.T) {
			key := "synthetic-handover-stop-" + finisher
			k, fault, ctl := adoptionKit(t, key+":matter")
			before := k.adoptionCounts()
			body := startLostIntake(t, k, fault, ctl, key)
			db := k.ModuleDB("intake")
			if _, err := db.Exec(`CREATE FUNCTION synthetic_handover_stop() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic stop before the hand-over is saved'; END $$;
CREATE TRIGGER synthetic_handover_stop BEFORE INSERT ON workflow_adoptions FOR EACH ROW EXECUTE FUNCTION synthetic_handover_stop()`); err != nil {
				t.Fatal(err)
			}
			stopped := k.want(k.phoneAs(coretest.Attorney, body), http.StatusConflict)
			if k.code(stopped) != "payment_continuation_pending" || !strings.Contains(stopped.Body, "do not pay again") {
				t.Fatalf("the stopped hand-over did not ask for a retry: %s", stopped.Body)
			}
			if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Staff.ID ||
				k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 0 ||
				k.moduleCount(`SELECT count(*) FROM retry_requests WHERE principal=$1 AND idempotency_key=$2`, "user:"+k.Staff.ID, key+":matter") != 1 ||
				k.moduleCount(`SELECT count(*) FROM adoption_attempts WHERE workflow_key=$1 AND from_principal=$2 AND to_principal=$3`, key, "user:"+k.Staff.ID, "user:"+k.Attorney.ID) != 1 {
				t.Fatal("the stopped hand-over changed Intake's owner, or lost the attempt that lets the next try finish it")
			}
			if _, err := db.Exec(`DROP TRIGGER synthetic_handover_stop ON workflow_adoptions; DROP FUNCTION synthetic_handover_stop()`); err != nil {
				t.Fatal(err)
			}

			done := k.want(k.phoneAs(finisher, body), http.StatusCreated)
			wantOneOfEach(t, k, ctl, before, done)
			owner := k.As(finisher).ID
			if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+owner ||
				k.moduleCount(`SELECT count(*) FROM adoption_attempts WHERE workflow_key=$1`, key) != 0 {
				t.Fatal("the next try did not finish the hand-over")
			}
			// Intake audits a change of its own owner. The staff member who started the
			// intake stays its owner, so that case adds no row; core audits its own moves.
			audits := k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key)
			if (finisher == coretest.Staff && audits != 0) || (finisher != coretest.Staff && (audits != 1 || k.adoptions(key, k.Staff.ID, owner) != 1)) {
				t.Fatalf("hand-over audit rows: %d", audits)
			}
			if k.moduleCount(`SELECT count(*) FROM retry_requests WHERE principal<>$1 AND left(idempotency_key,length($2)+1)=$2 || ':'`, "user:"+owner, key) != 0 {
				t.Fatal("saved requests were left with someone who is not the owner")
			}
			again := k.want(k.phoneAs(finisher, body), http.StatusOK)
			wantOneOfEach(t, k, ctl, before, again)
		})
	}
}

// Core refuses the hand-over when the saved requests are not the named person's.
// Intake's owner stays where it was, staff are told what to do, the card is not
// charged again, and the staff member who started the intake can still finish it.
func TestAdoptionRefusedByCoreKeepsTheOwner(t *testing.T) {
	key := "synthetic-handover-refused"
	k, fault, ctl := adoptionKit(t, key+":matter")
	before := k.adoptionCounts()
	body := startLostIntake(t, k, fault, ctl, key)
	db := k.ModuleDB("intake")
	// Intake's own records name the admin, while core made every request for the
	// staff member. Core must refuse to move another person's requests.
	if _, err := db.Exec(`UPDATE retry_workflows SET principal=$2 WHERE workflow_key=$1`, key, "user:"+k.Admin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE retry_requests SET principal=$2 WHERE principal=$3 AND left(idempotency_key,length($1)+1)=$1 || ':'`, key, "user:"+k.Admin.ID, "user:"+k.Staff.ID); err != nil {
		t.Fatal(err)
	}
	notices := k.Count(`SELECT count(*) FROM core.notifications`)
	refused := k.want(k.phoneAs(coretest.Attorney, body), http.StatusConflict)
	if k.code(refused) != "workflow_adoption_refused" || !strings.Contains(refused.Body, "Do not pay again.") || !strings.Contains(refused.Body, "Ask the staff member who started it") {
		t.Fatalf("core's refusal did not tell staff what to do: %s", refused.Body)
	}
	if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Admin.ID ||
		k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 0 ||
		k.moduleCount(`SELECT count(*) FROM retry_requests WHERE principal=$1`, "user:"+k.Attorney.ID) != 0 {
		t.Fatal("a refused hand-over changed Intake's owner, its saved requests or its audit")
	}
	if ctl.processor.Charges() != 1 || k.matters() != before.matters+1 || k.payments() != before.payments {
		t.Fatalf("a refused hand-over charged or wrote again: charges=%d", ctl.processor.Charges())
	}
	if k.Count(`SELECT count(*) FROM core.notifications`) <= notices {
		t.Fatal("a refused hand-over of a paid intake did not alert the admins")
	}
	// Put Intake's records back. The staff member who started the intake finishes it;
	// the attempt the refused hand-over left behind moves nothing.
	if _, err := db.Exec(`UPDATE retry_workflows SET principal=$2 WHERE workflow_key=$1`, key, "user:"+k.Staff.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE retry_requests SET principal=$2 WHERE principal=$3 AND left(idempotency_key,length($1)+1)=$1 || ':'`, key, "user:"+k.Staff.ID, "user:"+k.Admin.ID); err != nil {
		t.Fatal(err)
	}
	done := k.want(k.phoneAs(coretest.Staff, body), http.StatusCreated)
	wantOneOfEach(t, k, ctl, before, done)
	if k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 0 || k.moduleCount(`SELECT count(*) FROM adoption_attempts WHERE workflow_key=$1`, key) != 0 {
		t.Fatal("the owner's own retry was recorded as a hand-over")
	}
}
