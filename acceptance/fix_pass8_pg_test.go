package acceptance

import (
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

type pass8ReadFault struct {
	mode     atomic.Int32
	zone     atomic.Bool
	settings atomic.Int32
	hits     atomic.Int32
}

func (f *pass8ReadFault) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	mode := f.mode.Load()
	if mode != 0 && r.Method == http.MethodGet {
		path := r.URL.Path
		if path == "/api/v1/firm-profile" {
			f.zone.Store(true)
		}
		fail := false
		switch mode {
		case 1, 2: // holdSlot's settings read, then slotAllowed's settings read.
			if f.zone.Load() && path == "/api/v1/modules/intake/settings" {
				fail = f.settings.Add(1) == mode
			}
		case 3, 4, 6:
			fail = path == "/api/v1/calendar-events" && r.URL.Query().Get("view") == "occupancy"
		case 5:
			fail = path == "/api/v1/firm-profile" || path == "/api/v1/settings/firm.time_zone"
		}
		if fail {
			f.hits.Add(1)
			if mode == 4 {
				return nil, errors.New("synthetic availability transport failure")
			}
			if mode == 6 {
				return pass4Response(r, http.StatusUnprocessableEntity), nil
			}
			return pass4Response(r, http.StatusServiceUnavailable), nil
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

func pass8FailCalendarSnapshot(t *testing.T, k *kit) {
	t.Helper()
	if _, err := k.ModuleDB("intake").Exec(`CREATE FUNCTION synthetic_pass8_calendar_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.path='/api/v1/calendar-events' THEN RAISE EXCEPTION 'synthetic calendar save failure'; END IF; RETURN NEW; END $$;
CREATE TRIGGER synthetic_pass8_calendar_failure BEFORE INSERT ON retry_requests FOR EACH ROW EXECUTE FUNCTION synthetic_pass8_calendar_failure()`); err != nil {
		t.Fatal(err)
	}
}

func pass8RestoreCalendarSnapshot(t *testing.T, k *kit) {
	t.Helper()
	if _, err := k.ModuleDB("intake").Exec(`DROP TRIGGER synthetic_pass8_calendar_failure ON retry_requests; DROP FUNCTION synthetic_pass8_calendar_failure()`); err != nil {
		t.Fatal(err)
	}
}

func TestFixPass8StaffTransientHold(t *testing.T) {
	k := newKit(t)
	fault := &pass8ReadFault{}
	k.coreHTTP = &http.Client{Transport: fault}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.setFee()
	key := "synthetic-pass8-hold"
	initial := k.slots(false)[0]
	body := k.phoneBody(phoneIn{key: key, email: k.email("hold"), phone: k.phone(), method: "check", date: initial.Date, clock: initial.Time})
	pass8FailCalendarSnapshot(t, k)
	beforeM, beforeP, beforeE := k.matters(), k.payments(), k.events()
	k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusBadGateway)
	matter := k.moduleString(`SELECT matter_id FROM call_progress WHERE idempotency_key=$1`, key)
	for i, phase := range []string{"hold settings", "availability settings", "availability server", "availability transport", "firm zone"} {
		t.Run(phase, func(t *testing.T) {
			fault.zone.Store(false)
			fault.settings.Store(0)
			fault.hits.Store(0)
			if phase == "firm zone" {
				body["starts_at"] = initial.Start
			}
			fault.mode.Store(int32(i + 1))
			k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusBadGateway)
			fault.mode.Store(0)
			delete(body, "starts_at")
			if fault.hits.Load() == 0 || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1 AND starts_at=$2`, key, initial.Start) != 1 {
				t.Fatal("transient retry lost its original hold or failed to exercise the fault")
			}
			other := k.phoneBody(phoneIn{key: "synthetic-pass8-other-" + phase, email: k.email("other"), phone: k.phone(), date: initial.Date, clock: initial.Time})
			refused := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", other), http.StatusConflict)
			if k.code(refused) != "slot_unavailable" {
				t.Fatalf("another workflow was not refused: %s", refused.Body)
			}
		})
	}
	body["date"] = "invalid"
	invalid := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusUnprocessableEntity)
	if k.code(invalid) != "validation_failed" || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 0 {
		t.Fatal("validation failure retained the stale hold")
	}
	body["date"] = initial.Date
	k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusBadGateway)
	fault.hits.Store(0)
	fault.mode.Store(6)
	k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusUnprocessableEntity)
	fault.mode.Store(0)
	if fault.hits.Load() == 0 || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 0 {
		t.Fatal("core validation failure retained the stale hold or fault was not exercised")
	}
	pass8RestoreCalendarSnapshot(t, k)
	paid := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusCreated)
	k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusOK)
	if k.str(paid, "matter_id") != matter || k.matters() != beforeM+1 || k.payments() != beforeP+1 || k.events() != beforeE+1 || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 0 {
		t.Fatal("recovery duplicated records or retained the hold")
	}
}

func TestFixPass8ApprovedSlotUnavailable(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	key := "synthetic-pass8-approved"
	initial := k.slots(false)[0]
	body := k.phoneBody(phoneIn{key: key, email: k.email("approved"), phone: k.phone(), method: "card", token: fakeCardToken(t), date: initial.Date, clock: initial.Time})
	pass8FailCalendarSnapshot(t, k)
	beforeM, beforeP := k.matters(), k.payments()
	var result coretest.Resp
	k.whileRunning(func() { result = k.do(coretest.Staff, "POST", "/api/phone-intake", "", body) })
	pending := k.want(result, http.StatusConflict)
	if k.code(pending) != "payment_continuation_pending" || ctl.processor.Charges() != 1 {
		t.Fatalf("did not stop after approval: %s", pending.Body)
	}
	at := mustTime(initial.Start)
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic occupied approved slot", "kind": "block", "starts_at": initial.Start, "ends_at": at.Add(30 * time.Minute).Format(time.RFC3339)})
	body["payment"].(map[string]any)["token"] = ""
	const slotTitle = "Card approved but the consult time was taken; staff must book a new time"
	refused := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
	if k.code(refused) != "slot_unavailable" || strings.Contains(refused.Body, "Retry with the same key") || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 0 {
		t.Fatalf("approved slot conflict was hidden or retained a hold: %s", refused.Body)
	}
	if k.Count(`SELECT count(*) FROM core.notifications WHERE title=$1`, slotTitle) == 0 {
		t.Fatal("admins were not told that a paid intake lost its consult time")
	}
	notices := k.Count(`SELECT count(*) FROM core.notifications WHERE title=$1`, slotTitle)
	again := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
	if k.code(again) != "slot_unavailable" || k.Count(`SELECT count(*) FROM core.notifications WHERE title=$1`, slotTitle) != notices {
		t.Fatal("a repeated slot refusal notified the admins again")
	}
	pick := k.slots(false)[0]
	body["date"], body["time"] = pick.Date, pick.Time
	pass8RestoreCalendarSnapshot(t, k)
	k.whileRunning(func() { result = k.do(coretest.Staff, "POST", "/api/phone-intake", "", body) })
	paid := k.want(result, http.StatusCreated)
	k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusOK)
	event := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+k.str(paid, "calendar_event_id"), nil)
	if !mustTime(k.str(event, "starts_at")).Equal(mustTime(pick.Start)) || ctl.processor.Charges() != 1 || k.matters() != beforeM+1 || k.payments() != beforeP+1 || k.cardPayments(k.str(paid, "matter_id")) != 1 {
		t.Fatal("new slot recovery lost or duplicated the approved payment")
	}
}
