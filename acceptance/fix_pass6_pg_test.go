package acceptance

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestFixPass6PublicEmergencyRetry(t *testing.T) {
	k, p, lead, _, ctl, fault := reviewFixCard(t)
	fault.failContact.Store(true)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
	// Approved but incomplete returns to booking. Emergency is a user choice there.
	slots := k.want(p.do("GET", "/p/intake/api/public/slots?step_token="+url.QueryEscape(p.tok)+"&emergency=true", nil), http.StatusOK)
	var offers struct {
		Slots []slot `json:"slots"`
	}
	k.decode(slots, &offers)
	if len(offers.Slots) == 0 {
		t.Fatal("no emergency slots")
	}
	pick := offers.Slots[0]
	booked := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": pick.Date, "time": pick.Time, "format": pick.Format, "emergency": true}), http.StatusOK)
	p.tok = k.str(booked, "step_token")
	fault.failContact.Store(false)
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
	if ctl.processor.Charges() != 1 || k.cardPayments(k.str(paid, "matter_id")) != 1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 {
		t.Fatal("emergency retry duplicated or lost approval")
	}
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusOK)
}

func TestFixPass6PublicApprovedConflictAlert(t *testing.T) {
	for _, phase := range []string{"workflow", "outbound", "booked"} {
		t.Run(phase, func(t *testing.T) {
			k, p, lead, _, ctl, fault := reviewFixCard(t)
			fault.failContact.Store(phase == "workflow")
			fault.failRecord.Store(phase == "outbound")
			fault.failCompletion.Store(phase == "booked")
			k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
			db := k.ModuleDB("intake")
			// Discard the prior delivered notice claim so this conflict must independently notify.
			if _, err := db.Exec(`DELETE FROM outage_alerts`); err != nil {
				t.Fatal(err)
			}
			if phase == "workflow" {
				var payload map[string]any
				if err := json.Unmarshal([]byte(k.moduleString(`SELECT payload_json FROM leads WHERE id=$1`, lead)), &payload); err != nil {
					t.Fatal(err)
				}
				payload["email"] = "changed@example.test"
				raw, _ := json.Marshal(payload)
				if _, err := db.Exec(`UPDATE leads SET payload_json=$2 WHERE id=$1`, lead, string(raw)); err != nil {
					t.Fatal(err)
				}
			} else {
				// Force an outbound caller conflict after workflow validation, including
				// after a durable booking but before the final timeline write.
				if _, err := db.Exec(`UPDATE retry_requests SET input_sha256='synthetic-mismatch' WHERE idempotency_key=$1`, func() string {
					if phase == "outbound" {
						return lead + ":email"
					}
					return lead + ":booked"
				}()); err != nil {
					t.Fatal(err)
				}
				// The durable snapshot exists before the transport failure.
				fault.failCompletion.Store(false)
				fault.failRecord.Store(false)
			}
			notices := k.Count(`SELECT count(*) FROM core.notifications`)
			conflict := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusConflict)
			if k.code(conflict) != "idempotency_conflict" || !strings.Contains(conflict.Body, "Contact the firm") || !strings.Contains(conflict.Body, "do not pay again") || strings.Contains(conflict.Body, "key") {
				t.Fatalf("public message: %s", conflict.Body)
			}
			if k.Count(`SELECT count(*) FROM core.notifications`) <= notices || ctl.processor.Charges() != 1 {
				t.Fatal("approved conflict missed staff alert or charged again")
			}
		})
	}
}

func TestFixPass6StaffBookingRetries(t *testing.T) {
	for _, phase := range []string{"decline", "hold failure"} {
		t.Run(phase, func(t *testing.T) {
			k := installed(t)
			k.firm()
			k.setFee()
			ctl := &payCtl{}
			k.installProcessor(ctl)
			body := k.phoneBody(phoneIn{key: "synthetic-pass6-booking", email: k.email("retry"), phone: k.phone(), method: "card", token: fakeCardToken(t)})
			initial := k.slots(false)[0]
			body["date"], body["time"], body["format"] = initial.Date, initial.Time, initial.Format
			if phase == "decline" {
				ctl.processor.DeclineNext("card_declined")
			} else {
				at := mustTime(initial.Start)
				k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic occupied slot", "kind": "block", "starts_at": initial.Start, "ends_at": at.Add(30 * time.Minute).Format(time.RFC3339)})
			}
			result := k.do(coretest.Staff, "POST", "/api/phone-intake", "", body)
			if phase == "decline" {
				k.want(result, http.StatusPaymentRequired)
			} else {
				k.want(result, http.StatusConflict)
				if k.code(result) != "slot_unavailable" {
					t.Fatalf("not a hold failure: %s", result.Body)
				}
			}
			var replacement slot
			for _, pick := range k.slots(false) {
				if pick.Start != initial.Start {
					replacement = pick
					break
				}
			}
			if replacement.Start == "" {
				t.Fatal("no replacement slot")
			}
			body["date"], body["time"], body["format"] = replacement.Date, replacement.Time, "telephone"
			body["phone"] = strings.TrimPrefix(body["phone"].(string), "+") // Same E.164, different formatting.
			body["payment"].(map[string]any)["token"] = fakeCardToken(t)
			var paid coretest.Resp
			k.whileRunning(func() { paid = k.do(coretest.Staff, "POST", "/api/phone-intake", "", body) })
			k.want(paid, http.StatusCreated)
			event := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+k.str(paid, "calendar_event_id"), nil)
			if !mustTime(k.str(event, "starts_at")).Equal(mustTime(replacement.Start)) || ctl.processor.Charges() != 1 || k.cardPayments(k.str(paid, "matter_id")) != 1 {
				t.Fatalf("booking retry: %s; event=%s; want=%s; charges=%d; payments=%d", paid.Body, event.Body, replacement.Start, ctl.processor.Charges(), k.cardPayments(k.str(paid, "matter_id")))
			}
			body["phone"] = "+" + body["phone"].(string)
			k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusOK)
			body["email"] = k.email("different")
			conflict := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
			if k.code(conflict) != "idempotency_conflict" {
				t.Fatalf("changed caller not refused: %s", conflict.Body)
			}
		})
	}
	for _, choice := range []string{"same slot", "free different slot", "taken then free slot"} {
		t.Run("saved matter/"+choice, func(t *testing.T) {
			k := installed(t)
			k.firm()
			k.setFee()
			key := "synthetic-pass7-booking"
			initial := k.slots(false)[0]
			body := k.phoneBody(phoneIn{key: key, email: k.email("saved-matter"), phone: k.phone(), method: "check", date: initial.Date, clock: initial.Time})
			db := k.ModuleDB("intake")
			// Fail only the calendar snapshot, after the matter and payment exist.
			if _, err := db.Exec(`CREATE FUNCTION synthetic_pass7_calendar_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.path='/api/v1/calendar-events' THEN RAISE EXCEPTION 'synthetic calendar save failure'; END IF; RETURN NEW; END $$;
CREATE TRIGGER synthetic_pass7_calendar_failure BEFORE INSERT ON retry_requests FOR EACH ROW EXECUTE FUNCTION synthetic_pass7_calendar_failure()`); err != nil {
				t.Fatal(err)
			}
			beforeM, beforeP, beforeE := k.matters(), k.payments(), k.events()
			k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusBadGateway)
			matter := k.moduleString(`SELECT matter_id FROM call_progress WHERE idempotency_key=$1`, key)
			if matter == "" || k.matters() != beforeM+1 || k.payments() != beforeP+1 || k.events() != beforeE || k.moduleCount(`SELECT count(*) FROM retry_requests WHERE idempotency_key=$1`, key+":event") != 0 || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1 AND starts_at=$2`, key, initial.Start) != 1 {
				t.Fatal("failure did not retain the matter and original hold before the calendar snapshot")
			}
			replacement := initial
			if choice != "same slot" {
				replacement = k.slots(false)[0]
				if choice == "taken then free slot" {
					at := mustTime(replacement.Start)
					// A different workflow's hold must refuse B and also release A.
					if _, err := db.Exec(`INSERT INTO slot_holds(owner,starts_at,ends_at,expires_at) SELECT 'synthetic-other-workflow',$2,$3,expires_at FROM slot_holds WHERE owner=$1`, key, replacement.Start, at.Add(30*time.Minute)); err != nil {
						t.Fatal(err)
					}
					body["date"], body["time"] = replacement.Date, replacement.Time
					held := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
					if k.code(held) != "slot_unavailable" || k.events() != beforeE || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 0 || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner='synthetic-other-workflow'`) != 1 {
						t.Fatalf("held retry slot was not refused and the stale hold released: %s", held.Body)
					}
					if _, err := db.Exec(`DELETE FROM slot_holds WHERE owner='synthetic-other-workflow'`); err != nil {
						t.Fatal(err)
					}
					k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic occupied retry slot", "kind": "block", "starts_at": replacement.Start, "ends_at": at.Add(30 * time.Minute).Format(time.RFC3339)})
					beforeE++
					body["date"], body["time"] = replacement.Date, replacement.Time
					refused := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
					if k.code(refused) != "slot_unavailable" || k.events() != beforeE || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 0 {
						t.Fatalf("taken retry slot was not refused and the stale hold released: %s", refused.Body)
					}
					replacement = k.slots(false)[0]
					// The refused attempt released A too; choose a different free slot.
					for _, pick := range k.slots(false) {
						if !mustTime(pick.Start).Before(mustTime(initial.Start).Add(30 * time.Minute)) {
							replacement = pick
							break
						}
					}
				}
				if replacement.Start == initial.Start {
					t.Fatal("no different free slot")
				}
			}
			body["date"], body["time"] = replacement.Date, replacement.Time
			// Keep the snapshot fault for one retry to observe the actual new hold.
			k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusBadGateway)
			if k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 1 || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1 AND starts_at=$2`, key, replacement.Start) != 1 || (choice != "same slot" && k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1 AND starts_at=$2`, key, initial.Start) != 0) {
				t.Fatal("retry failed to replace the original hold with the chosen free slot")
			}
			if _, err := db.Exec(`DROP TRIGGER synthetic_pass7_calendar_failure ON retry_requests; DROP FUNCTION synthetic_pass7_calendar_failure()`); err != nil {
				t.Fatal(err)
			}
			paid := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusCreated)
			k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusOK)
			event := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+k.str(paid, "calendar_event_id"), nil)
			if k.str(paid, "matter_id") != matter || !mustTime(k.str(event, "starts_at")).Equal(mustTime(replacement.Start)) || k.matters() != beforeM+1 || k.payments() != beforeP+1 || k.events() != beforeE+1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE matter_id=$1`, matter) != 1 || k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 0 {
				t.Fatalf("retry duplicated records, booked the wrong slot or left a hold: %s", paid.Body)
			}
		})
	}
}

// Any attorney, staff member or admin adopts a coworker's approved phone intake with the
// original details. Changed details are refused and alert the admins.
func TestFixPass6FirmAdoption(t *testing.T) {
	for _, phase := range []string{"before records", "lost matter", "completed replay"} {
		t.Run(phase, func(t *testing.T) {
			k := newKit(t)
			fault := &fixPass4Transport{losePath: "/api/v1/matters"}
			fault.lose.Store(phase != "before records")
			k.coreHTTP = &http.Client{Transport: fault}
			k.Install(k.signed)
			k.ApproveAll("intake")
			k.firm()
			k.setFee()
			ctl := &payCtl{}
			k.installProcessor(ctl)
			key := "synthetic-pass6-adopt"
			originalEmail := k.email("adopt")
			body := k.phoneBody(phoneIn{key: key, email: originalEmail, phone: k.phone(), method: "card", token: fakeCardToken(t)})
			if phase == "before records" {
				delete(body, "date")
				delete(body, "time")
				delete(body, "format")
				fault.zoneRead.Store(0)
				fault.fallbackAt.Store(1)
			}
			beforeM, beforeC := k.matters(), k.Count(`SELECT count(*) FROM core.contacts`)
			k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
			if ctl.processor.Charges() != 1 {
				t.Fatal("no stored approval")
			}
			fault.fallbackAt.Store(0)
			body["payment"].(map[string]any)["token"] = ""
			if phase == "completed replay" {
				var paid coretest.Resp
				k.whileRunning(func() { paid = k.do(coretest.Staff, "POST", "/api/phone-intake", "", body) })
				k.want(paid, http.StatusCreated)
			}
			notices := k.Count(`SELECT count(*) FROM core.notifications`)
			body["email"] = k.email("changed")
			conflict := k.want(k.do(coretest.Attorney, "POST", "/api/phone-intake", "", body), http.StatusConflict)
			if k.code(conflict) != "idempotency_conflict" || k.Count(`SELECT count(*) FROM core.notifications`) <= notices {
				t.Fatalf("changed details conflict did not alert: %s", conflict.Body)
			}
			k.want(k.do(coretest.Admin, "POST", "/api/phone-intake", "", body), http.StatusConflict)
			if k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 0 {
				t.Fatal("a changed identity was adopted")
			}
			body["email"] = originalEmail
			if phase == "lost matter" {
				// Exercise the actual public-core gap as well as Intake's hold.
				// This is the byte-identical, already committed staff request.
				fault.mu.Lock()
				raw := append([]byte(nil), fault.bodies[key+":matter"][0]...)
				fault.mu.Unlock()
				denied := k.ModuleClient("intake").Do("POST", "/api/v1/matters", json.RawMessage(raw), "Idempotency-Key", key+":matter", "X-Togavsu-Context-Token", k.ContextFor(coretest.Admin, "intake", ""))
				k.want(denied, http.StatusConflict)
				if k.code(denied) != "conflict" || !strings.Contains(denied.Body, "idempotency key was already used") {
					t.Fatalf("core adoption contract changed; re-evaluate pending hold: %s", denied.Body)
				}
				pending := k.want(k.do(coretest.Admin, "POST", "/api/phone-intake", "", body), http.StatusConflict)
				if k.code(pending) != "workflow_adoption_pending" || k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Staff.ID || k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 0 {
					t.Fatalf("partial adoption stranded original owner: %s", pending.Body)
				}
				var resumed coretest.Resp
				k.whileRunning(func() { resumed = k.do(coretest.Staff, "POST", "/api/phone-intake", "", body) })
				k.want(resumed, http.StatusCreated)
				fault.sameBody(t, key+":matter")
			}
			k.setCoreFee(25000)
			var adopted coretest.Resp
			k.whileRunning(func() { adopted = k.do(coretest.Attorney, "POST", "/api/phone-intake", "", body) })
			k.wantOne(adopted, http.StatusCreated, http.StatusOK)
			if k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1 AND from_principal=$2 AND to_principal=$3 AND adopted_at IS NOT NULL`, key, "user:"+k.Staff.ID, "user:"+k.Attorney.ID) != 1 {
				t.Fatal("missing adoption audit")
			}
			if k.matters() != beforeM+1 || k.Count(`SELECT count(*) FROM core.contacts`) != beforeC+1 || ctl.processor.Charges() != 1 || k.cardPayments(k.str(adopted, "matter_id")) != 1 {
				t.Fatalf("adoption duplicated records: %s", adopted.Body)
			}
			k.want(k.do(coretest.Attorney, "POST", "/api/phone-intake", "", body), http.StatusOK)
			if k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 1 {
				t.Fatal("replay repeated adoption")
			}
			// The original staff member can pick the finished intake back up the same way,
			// with its own audit row, and nothing is charged or written again.
			back := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusOK)
			if k.str(back, "matter_id") != k.str(adopted, "matter_id") || ctl.processor.Charges() != 1 || k.matters() != beforeM+1 {
				t.Fatalf("taking the intake back duplicated records: %s", back.Body)
			}
			if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Staff.ID ||
				k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1 AND from_principal=$2 AND to_principal=$3`, key, "user:"+k.Attorney.ID, "user:"+k.Staff.ID) != 1 {
				t.Fatal("taking the intake back was not audited")
			}
		})
	}
}

func TestFixPass6StaffSavedCalendarRetry(t *testing.T) {
	k := newKit(t)
	fault := &fixPass4Transport{losePath: "/api/v1/calendar-events"}
	fault.lose.Store(true)
	k.coreHTTP = &http.Client{Transport: fault}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.setFee()
	key := "synthetic-pass6-calendar"
	body := k.phoneBody(phoneIn{key: key, email: k.email("calendar"), phone: k.phone(), method: "check"})
	before := k.events()
	k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusBadGateway)
	if k.events() != before+1 {
		t.Fatal("did not commit calendar create")
	}
	delete(body, "date")
	delete(body, "time")
	delete(body, "format")
	body["emergency"] = true
	paid := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusCreated)
	if k.events() != before+1 || k.str(paid, "calendar_event_id") == "" || k.moduleCount(`SELECT count(*) FROM bookings WHERE matter_id=$1`, k.str(paid, "matter_id")) != 1 {
		t.Fatal("retry omitted or duplicated original event")
	}
	fault.sameBody(t, key+":event")
}

func TestFixPass6AdoptionRespectsAttachedMatterWall(t *testing.T) {
	k := newKit(t)
	fault := &fixPass4Transport{}
	k.coreHTTP = &http.Client{Transport: fault}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.setFee()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	k.Wall(k.Open, k.Staff)
	key := "synthetic-pass6-adoption-wall"
	body := k.phoneBody(phoneIn{key: key, email: k.email("wall"), phone: k.phone(), method: "card", token: fakeCardToken(t)})
	delete(body, "date")
	delete(body, "time")
	delete(body, "format")
	body["attach_matter_id"] = k.Open
	fault.zoneRead.Store(0)
	fault.fallbackAt.Store(1)
	k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
	if ctl.processor.Charges() != 1 || k.moduleCount(`SELECT count(*) FROM retry_requests WHERE idempotency_key=$1`, key+":matter") != 0 {
		t.Fatal("did not stop approval before records")
	}
	fault.fallbackAt.Store(0)
	body["payment"].(map[string]any)["token"] = ""
	k.want(k.do(coretest.Admin, "POST", "/api/phone-intake", "", body), http.StatusConflict)
	if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Staff.ID || k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 0 {
		t.Fatal("admin outside attached matter wall changed ownership")
	}
	// Restoring ordinary access makes the same original-detail admin retry eligible.
	k.Wall(k.Open, k.Staff, k.Admin)
	var paid coretest.Resp
	k.whileRunning(func() { paid = k.do(coretest.Admin, "POST", "/api/phone-intake", "", body) })
	k.want(paid, http.StatusCreated)
	if k.str(paid, "matter_id") != k.Open || ctl.processor.Charges() != 1 || k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 1 {
		t.Fatal("authorized adoption failed or recharged")
	}
}
