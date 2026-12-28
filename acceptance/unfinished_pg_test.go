package acceptance

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Unfinished staff phone intakes and abandoned public bookings, against the real core.

type unfinishedEntry struct {
	ID         string         `json:"id"`
	Key        string         `json:"idempotency_key"`
	Name       string         `json:"name"`
	Card       string         `json:"card"`
	Mine       bool           `json:"mine"`
	Holder     string         `json:"held_by_user_id"`
	CanDismiss bool           `json:"can_dismiss"`
	URL        string         `json:"url"`
	Details    map[string]any `json:"details"`
}

func (k *kit) unfinished(who string) []unfinishedEntry {
	k.t.Helper()
	var out struct {
		Unfinished []unfinishedEntry `json:"unfinished"`
	}
	k.decode(k.want(k.do(who, "GET", "/api/phone-intake/unfinished", "", nil), http.StatusOK), &out)
	return out.Unfinished
}

// takeoverKit is a firm with a consultation fee whose Intake loses the answer to the
// request sent under lose. No card processor is involved.
func takeoverKit(t *testing.T, lose string) (*kit, *lostAnswer) {
	t.Helper()
	// Hold the booking clock steady: a real midnight rollover can invalidate
	// the first offered standard slot before the injected lost write occurs.
	k := newKitAt(t, time.Now().UTC())
	fault := &lostAnswer{key: lose}
	fault.armed.Store(true)
	k.coreHTTP = &http.Client{Transport: fault}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.setFee()
	return k, fault
}

// A check or cash intake stops after each kind of record it writes: core commits the
// write and the answer is lost. Another person finds it under Unfinished and finishes
// it from the saved details under the same key. Nothing is made twice.
func TestTakeoverCheckAndCashAfterEachLostWrite(t *testing.T) {
	for _, method := range []string{"check", "cash"} {
		for _, step := range []string{"contact", "phone", "email", "matter", "party", "pay", "event", "note", "timeline", "conflict:0"} {
			t.Run(method+"/"+step, func(t *testing.T) {
				key := "synthetic-takeover-" + method + "-" + strings.ReplaceAll(step, ":", "-")
				k, fault := takeoverKit(t, key+":"+step)
				before := k.adoptionCounts()
				body := k.phoneBody(phoneIn{key: key, email: k.email("takeover"), phone: k.phone(), method: method, notes: "Synthetic call note."})
				stopped := k.do(coretest.Staff, "POST", "/api/phone-intake", "", body)
				if stopped.Code < http.StatusBadRequest || fault.lost.Load() != 1 || k.moduleCount(`SELECT count(*) FROM intake_calls WHERE idempotency_key=$1`, key) != 0 {
					t.Fatalf("the intake did not stop on the lost answer: %d lost=%d %s", stopped.Code, fault.lost.Load(), stopped.Body)
				}
				if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Staff.ID {
					t.Fatal("the unfinished intake does not belong to the staff member who started it")
				}

				list := k.unfinished(coretest.Attorney)
				if len(list) != 1 || list[0].Key != key || list[0].Card != "none" || list[0].Mine || list[0].Holder != k.Staff.ID || list[0].Name != "Avery Sample" {
					t.Fatalf("the unfinished intake is not listed for another person: %+v", list)
				}
				if mine := k.unfinished(coretest.Staff); len(mine) != 1 || !mine[0].Mine {
					t.Fatalf("the unfinished intake is not listed for the person who started it: %+v", mine)
				}
				// Finish: send the saved details back under the same key.
				if list[0].Details["idempotency_key"] != key || list[0].Details["method"] != method {
					t.Fatalf("the saved details do not carry the key and method: %v", list[0].Details)
				}
				done := k.want(k.do(coretest.Attorney, "POST", "/api/phone-intake", "", list[0].Details), http.StatusCreated)
				check := func(r coretest.Resp) {
					t.Helper()
					matter := k.str(r, "matter_id")
					got := k.adoptionCounts()
					want := adoptionCounts{before.contacts + 1, before.matters + 1, before.events + 1, before.payments + 1}
					if got != want {
						t.Fatalf("records after the takeover: %+v, want %+v: %s", got, want, r.Body)
					}
					if matter == "" || k.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND method=$2 AND amount_cents=$3`, matter, method, feeCents) != 1 ||
						k.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1`, matter) != 1 || k.Count(`SELECT count(*) FROM core.calendar_events WHERE matter_id=$1`, matter) != 1 {
						t.Fatalf("the matter does not have one %s payment and one event: %s", method, r.Body)
					}
				}
				check(done)
				if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Attorney.ID || k.adoptions(key, k.Staff.ID, k.Attorney.ID) != 1 ||
					k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 1 || k.moduleCount(`SELECT count(*) FROM adoption_attempts WHERE workflow_key=$1`, key) != 0 {
					t.Fatal("the takeover was not saved with one audit row")
				}
				if k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, key) != 0 || len(k.unfinished(coretest.Attorney)) != 0 {
					t.Fatal("the saved details were not deleted when the intake was saved")
				}
				again := k.want(k.do(coretest.Attorney, "POST", "/api/phone-intake", "", list[0].Details), http.StatusOK)
				if k.str(again, "matter_id") != k.str(done, "matter_id") {
					t.Fatalf("the repeat returned another matter: %s", again.Body)
				}
				check(again)
				if k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 1 || k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, key) != 0 {
					t.Fatal("the repeat was audited as another takeover or saved the details again")
				}
			})
		}
	}
}

// A card was sent and its answer never arrived. Nobody else can take the intake over
// or dismiss it. The person who sent the card recovers it. Once the card is approved
// the intake still can't be dismissed, another person can finish it, and the card is
// charged once.
func TestTakeoverRefusedWhileCardPending(t *testing.T) {
	k, _, _, _, ctl, transport := reviewFixCard(t)
	token := fakeCardToken(t)
	phone := phoneIn{key: "synthetic-takeover-card-pending", email: k.email("pending"), phone: k.phone(), method: "card", token: token}
	phone.date, phone.clock = k.bookable(false)
	key := phone.key
	transport.loseAuthorize.Store(true)
	lost := k.postPhoneDuring(coretest.Staff, phone)
	if lost.Code < http.StatusBadRequest || ctl.processor.Charges() != 1 || transport.authorizations.Load() != 1 {
		t.Fatalf("the card answer was not lost after one charge: %d %s", lost.Code, lost.Body)
	}
	// The details are saved before the charge, and never the card token.
	if k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1 AND position($2 in input_json)=0 AND input_json LIKE '%"PaymentToken":""%' AND input_json LIKE '%"AmountCents":0%'`, key, token) != 1 {
		t.Fatalf("the saved details are missing or hold the card token: %s", k.moduleString(`SELECT input_json FROM call_drafts WHERE workflow_key=$1`, key))
	}
	phone.token = ""
	for _, who := range []string{coretest.Attorney, coretest.Admin} {
		refused := k.want(k.postPhoneDuring(who, phone), http.StatusConflict)
		if k.code(refused) != "workflow_adoption_card_pending" || !strings.Contains(refused.Body, "Do not pay again.") {
			t.Fatalf("%s took over an intake whose card has no final answer: %s", who, refused.Body)
		}
	}
	if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Staff.ID || k.moduleCount(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1`, key) != 0 ||
		k.moduleCount(`SELECT count(*) FROM adoption_attempts WHERE workflow_key=$1`, key) != 0 || ctl.processor.Charges() != 1 || transport.authorizations.Load() != 1 {
		t.Fatal("a refused takeover changed the owner, was audited or sent the card again")
	}
	list := k.unfinished(coretest.Admin)
	if len(list) != 1 || list[0].Card != "pending" || list[0].CanDismiss {
		t.Fatalf("the pending card is not shown, or the intake can be dismissed: %+v", list)
	}
	id := list[0].ID
	pending := k.want(k.do(coretest.Admin, "POST", "/api/phone-intake/unfinished/"+id+"/dismiss", "", nil), http.StatusConflict)
	if k.code(pending) != "unfinished_card_pending" || k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, key) != 1 {
		t.Fatalf("an intake with a pending card was dismissed: %s", pending.Body)
	}

	// The person who sent the card recovers its answer. The intake then stops again.
	transport.failContact.Store(true)
	stopped := k.want(k.postPhoneDuring(coretest.Staff, phone), http.StatusConflict)
	if k.code(stopped) != "payment_continuation_pending" || !strings.Contains(k.moduleString(`SELECT result_json FROM card_intents WHERE workflow_key=$1`, key), `"approved"`) || ctl.processor.Charges() != 1 {
		t.Fatalf("the owner did not recover the approval: %s", stopped.Body)
	}
	list = k.unfinished(coretest.Admin)
	if len(list) != 1 || list[0].Card != "approved" || list[0].CanDismiss {
		t.Fatalf("the approved card is not shown, or the intake can be dismissed: %+v", list)
	}
	approved := k.want(k.do(coretest.Admin, "POST", "/api/phone-intake/unfinished/"+id+"/dismiss", "", nil), http.StatusConflict)
	if k.code(approved) != "unfinished_card_approved" || k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, key) != 1 {
		t.Fatalf("an intake with an approved card was dismissed: %s", approved.Body)
	}
	// The form for it never collects another card.
	page := k.want(k.do(coretest.Attorney, "GET", "/phone-intake?unfinished="+id, "", nil), http.StatusOK)
	if !strings.Contains(page.Body, `data-card-sent="true"`) || !strings.Contains(page.Body, "is not charged again") || !strings.Contains(page.Body, `name="idempotency_key" value="`+key+`"`) {
		t.Fatal("the form for an approved unfinished intake would collect a card again, or changed its key")
	}

	transport.failContact.Store(false)
	done := k.want(k.postPhoneDuring(coretest.Attorney, phone), http.StatusCreated)
	if ctl.processor.Charges() != 1 || transport.authorizations.Load() != 1 || k.cardPayments(k.str(done, "matter_id")) != 1 {
		t.Fatalf("the takeover charged the card again or recorded it twice: charges=%d %s", ctl.processor.Charges(), done.Body)
	}
	if k.moduleString(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key) != "user:"+k.Attorney.ID || k.adoptions(key, k.Staff.ID, k.Attorney.ID) != 1 ||
		k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, key) != 0 {
		t.Fatal("the takeover of the approved intake was not saved, or left the saved details behind")
	}
}

// The Unfinished list on Intake home and its endpoints: who sees an entry, the filled
// form under the same key, and dismissal by an admin.
func TestUnfinishedListFinishFormAndDismiss(t *testing.T) {
	key := "synthetic-unfinished-list"
	k, fault := takeoverKit(t, key+":note")
	before := k.adoptionCounts()
	body := k.phoneBody(phoneIn{key: key, email: k.email("unfinished"), phone: k.phone(), method: "check", notes: "Synthetic call note."})
	stopped := k.do(coretest.Staff, "POST", "/api/phone-intake", "", body)
	if stopped.Code < http.StatusBadRequest || fault.lost.Load() != 1 {
		t.Fatalf("the intake did not stop: %d %s", stopped.Code, stopped.Body)
	}
	list := k.unfinished(coretest.Attorney)
	if len(list) != 1 {
		t.Fatalf("unfinished list: %+v", list)
	}
	id := list[0].ID
	dismiss := "/api/phone-intake/unfinished/" + id + "/dismiss"
	for _, path := range []string{"/api/phone-intake/unfinished", "/api/phone-intake/unfinished/" + id} {
		k.want(k.do(coretest.ClientRole, "GET", path, "", nil), http.StatusForbidden)
	}
	k.want(k.do(coretest.ClientRole, "POST", dismiss, "", nil), http.StatusForbidden)
	one := k.want(k.do(coretest.Attorney, "GET", "/api/phone-intake/unfinished/"+id, "", nil), http.StatusOK)
	if k.str(one, "idempotency_key") != key || k.str(one, "card") != "none" || k.str(one, "matter_id") == "" {
		t.Fatalf("one unfinished intake: %s", one.Body)
	}

	// Intake home lists it with Finish for everyone and Dismiss for admins only.
	home := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
	if !strings.Contains(home.Body, `data-unfinished="`+id+`"`) || !strings.Contains(home.Body, ">Finish</a>") || strings.Contains(home.Body, dismiss) {
		t.Fatal("Intake home does not list the unfinished intake for staff, or offers staff Dismiss")
	}
	if adminHome := k.want(k.do(coretest.Admin, "GET", "/home", "", nil), http.StatusOK); !strings.Contains(adminHome.Body, dismiss) {
		t.Fatal("Intake home does not offer an admin Dismiss")
	}
	api := k.want(k.do(coretest.Staff, "GET", "/api/home", "", nil), http.StatusOK)
	if rows, _ := api.JSON["unfinished"].([]any); len(rows) != 1 {
		t.Fatalf("GET /api/home does not list the unfinished intake: %s", api.Body)
	}
	// Finish opens the filled form under the same key.
	page := k.want(k.do(coretest.Attorney, "GET", "/phone-intake?unfinished="+id, "", nil), http.StatusOK)
	for _, want := range []string{`name="idempotency_key" value="` + key + `"`, `name="first_name" value="Avery"`, `name="last_name" value="Sample"`, "Synthetic call note.", "saving it moves it to you", `value="check" checked`} {
		if !strings.Contains(page.Body, want) {
			t.Fatalf("the Finish form is missing %q", want)
		}
	}
	if strings.Contains(page.Body, "data-card-sent") {
		t.Fatal("a check intake's form says a card was sent")
	}

	// An entry naming a contact the viewer can't open is hidden from them everywhere.
	db := k.ModuleDB("intake")
	saved := k.moduleString(`SELECT input_json FROM call_drafts WHERE id=$1`, id)
	if _, err := db.Exec(`UPDATE call_drafts SET input_json=jsonb_set(input_json::jsonb,'{ContactID}',to_jsonb(gen_random_uuid()::text))::text WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if hidden := k.unfinished(coretest.Attorney); len(hidden) != 0 {
		t.Fatalf("an entry whose contact the viewer can't open is listed: %+v", hidden)
	}
	k.want(k.do(coretest.Attorney, "GET", "/api/phone-intake/unfinished/"+id, "", nil), http.StatusNotFound)
	k.want(k.do(coretest.Attorney, "GET", "/phone-intake?unfinished="+id, "", nil), http.StatusNotFound)
	k.want(k.do(coretest.Admin, "POST", dismiss, "", nil), http.StatusNotFound)
	if hiddenHome := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK); strings.Contains(hiddenHome.Body, `data-unfinished="`+id+`"`) {
		t.Fatal("Intake home lists an entry whose contact the viewer can't open")
	}
	if _, err := db.Exec(`UPDATE call_drafts SET input_json=$2 WHERE id=$1`, id, saved); err != nil {
		t.Fatal(err)
	}

	// Only an admin dismisses. The records already made stay.
	k.want(k.do(coretest.Staff, "POST", dismiss, "", nil), http.StatusForbidden)
	k.want(k.do(coretest.Attorney, "POST", dismiss, "", nil), http.StatusForbidden)
	gone := k.want(k.do(coretest.Admin, "POST", dismiss, "", nil), http.StatusOK)
	if gone.JSON["dismissed"] != true || k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, key) != 0 ||
		k.moduleCount(`SELECT count(*) FROM call_draft_dismissals WHERE workflow_key=$1 AND dismissed_by=$2`, key, "user:"+k.Admin.ID) != 1 ||
		k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, key) != 0 || len(k.unfinished(coretest.Admin)) != 0 {
		t.Fatalf("the dismissal did not delete the saved details with an audit row: %s", gone.Body)
	}
	k.want(k.do(coretest.Admin, "POST", dismiss, "", nil), http.StatusNotFound)
	if k.matters() != before.matters+1 || k.payments() != before.payments+1 {
		t.Fatal("dismissing changed the records already made in core")
	}
}

// abandonedBooking is a public intake whose card was approved and whose consult is on
// the calendar, and that stopped before the booking was saved. The module clock is the
// test's, so the client's silence can pass.
func abandonedBooking(t *testing.T) (k *kit, p *pub, lead, event string, ctl *payCtl, now time.Time) {
	t.Helper()
	now = time.Now().UTC()
	k = newKitAt(t, now)
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	// A client who comes back after the wait still holds a live step.
	k.setSetting("step_token_lifetime_minutes", "120")
	ctl = &payCtl{}
	k.installProcessor(ctl)
	p = k.public("SyntheticAbandoned/2026")
	p.start()
	lead = k.str(k.want(p.lead(k.email("abandoned"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	k.publicBook(p, lead)
	events := k.events()
	restore := failPass2Table(t, k, "bookings", "INSERT")
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
	restore()
	event = k.moduleString(`SELECT calendar_event_id FROM lead_calendar_events WHERE lead_id=$1`, lead)
	if event == "" || k.events() != events+1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 0 || ctl.processor.Charges() != 1 {
		t.Fatal("the public intake did not stop with a calendar event, no booking and one charge")
	}
	return k, p, lead, event, ctl, now
}

func (k *kit) abandoned(who string) []string {
	k.t.Helper()
	var out struct {
		Rows []struct {
			Lead string `json:"lead_id"`
		} `json:"abandoned_bookings"`
	}
	k.decode(k.want(k.do(who, "GET", "/api/abandoned-bookings", "", nil), http.StatusOK), &out)
	var ids []string
	for _, row := range out.Rows {
		ids = append(ids, row.Lead)
	}
	return ids
}

func (k *kit) abandonedNotices() int {
	k.t.Helper()
	return k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE '%on the calendar but was not finished%'`)
}

func (k *kit) eventStatus(id string) int {
	k.t.Helper()
	return k.Admin.Do("GET", "/api/v1/calendar-events/"+id, nil).Code
}

// The watch leaves an active lead alone, then notifies the admins once. Staff finish
// the booking: the same event, one payment, one charge.
func TestAbandonedBookingFinished(t *testing.T) {
	k, _, lead, event, ctl, now := abandonedBooking(t)
	finish, remove := "/api/leads/"+lead+"/finish-booking", "/api/leads/"+lead+"/remove-booking"
	ctx := context.Background()

	// The client was just here: not abandoned yet.
	if err := k.srv.RunWatches(ctx); err != nil {
		t.Fatal(err)
	}
	if k.abandonedNotices() != 0 || len(k.abandoned(coretest.Staff)) != 0 {
		t.Fatal("an active lead was treated as abandoned")
	}
	for _, path := range []string{finish, remove} {
		if early := k.want(k.do(coretest.Staff, "POST", path, "", nil), http.StatusConflict); k.code(early) != "booking_active" {
			t.Fatalf("%s ran while the client was active: %s", path, early.Body)
		}
	}
	*k.clock = now.Add(29 * time.Minute)
	if err := k.srv.RunWatches(ctx); err != nil {
		t.Fatal(err)
	}
	if k.abandonedNotices() != 0 {
		t.Fatal("the watch notified before thirty idle minutes")
	}

	*k.clock = now.Add(31 * time.Minute)
	for range 3 {
		if err := k.srv.RunWatches(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if k.abandonedNotices() != 1 || k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE '%on the calendar but was not finished%' AND link LIKE '%lead='||$1`, lead) != 1 {
		t.Fatalf("the admins were notified %d times, want once", k.abandonedNotices())
	}
	if got := k.abandoned(coretest.Attorney); len(got) != 1 {
		t.Fatalf("abandoned bookings: %v", got)
	}
	k.want(k.do(coretest.ClientRole, "GET", "/api/abandoned-bookings", "", nil), http.StatusForbidden)
	k.want(k.do(coretest.ClientRole, "POST", finish, "", nil), http.StatusForbidden)
	k.want(k.do(coretest.ClientRole, "POST", remove, "", nil), http.StatusForbidden)
	home := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
	page := k.want(k.do(coretest.Staff, "GET", "/lead?lead="+lead, "", nil), http.StatusOK)
	for _, body := range []string{home.Body, page.Body} {
		if !strings.Contains(body, finish) || !strings.Contains(body, remove) || !strings.Contains(body, "Finish booking") || !strings.Contains(body, "Remove from calendar") {
			t.Fatal("Intake home or the lead page does not offer Finish booking and Remove from calendar")
		}
	}
	if view := k.want(k.do(coretest.Staff, "GET", "/api/leads/"+lead, "", nil), http.StatusOK); view.JSON["booking_abandoned"] != true {
		t.Fatalf("the lead does not say its booking is abandoned: %s", view.Body)
	}

	events := k.events()
	done := k.want(k.do(coretest.Staff, "POST", finish, "", nil), http.StatusOK)
	matter := k.str(done, "matter_id")
	if done.JSON["booked"] != true || done.JSON["paid"] != true || matter == "" {
		t.Fatalf("finish booking: %s", done.Body)
	}
	if k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1 AND calendar_event_id=$2`, lead, event) != 1 || k.events() != events || k.eventStatus(event) != http.StatusOK ||
		ctl.processor.Charges() != 1 || k.cardPayments(matter) != 1 || k.moduleString(`SELECT step_reached FROM leads WHERE id=$1`, lead) != "paid" {
		t.Fatalf("the finished booking made another event, charged again or was not saved: charges=%d", ctl.processor.Charges())
	}
	if len(k.abandoned(coretest.Staff)) != 0 {
		t.Fatal("a finished booking is still listed as abandoned")
	}
	again := k.want(k.do(coretest.Attorney, "POST", finish, "", nil), http.StatusOK)
	if again.JSON["replayed"] != true || k.events() != events || ctl.processor.Charges() != 1 {
		t.Fatalf("finishing twice did more work: %s", again.Body)
	}
	if late := k.want(k.do(coretest.Attorney, "POST", remove, "", nil), http.StatusConflict); k.code(late) != "booking_finished" || k.eventStatus(event) != http.StatusOK {
		t.Fatalf("a finished booking was removed from the calendar: %s", late.Body)
	}
	if err := k.srv.RunWatches(ctx); err != nil {
		t.Fatal(err)
	}
	if k.abandonedNotices() != 1 {
		t.Fatal("a finished booking was notified again")
	}
}

// Staff remove the abandoned booking from the calendar. The client then comes back
// and books: a new event under a new key, with the card charged once.
func TestAbandonedBookingRemovedThenClientReturns(t *testing.T) {
	k, p, lead, event, ctl, now := abandonedBooking(t)
	finish, remove := "/api/leads/"+lead+"/finish-booking", "/api/leads/"+lead+"/remove-booking"
	*k.clock = now.Add(31 * time.Minute)
	matter := k.moduleString(`SELECT matter_id FROM leads WHERE id=$1`, lead)

	// Intake stops after core deleted the event and before Intake saved the removal.
	// The lead is still listed, and the next try finishes the job.
	restore := failPass2Table(t, k, "lead_calendar_removals", "INSERT")
	if stopped := k.do(coretest.Attorney, "POST", remove, "", nil); stopped.Code < http.StatusInternalServerError {
		t.Fatalf("the removal did not stop: %d %s", stopped.Code, stopped.Body)
	}
	restore()
	if k.eventStatus(event) != http.StatusNotFound || k.moduleCount(`SELECT count(*) FROM lead_calendar_removals WHERE lead_id=$1`, lead) != 0 || len(k.abandoned(coretest.Staff)) != 1 {
		t.Fatal("the stopped removal is not left for the next try")
	}

	gone := k.want(k.do(coretest.Attorney, "POST", remove, "", nil), http.StatusOK)
	if gone.JSON["removed"] != true || k.str(gone, "calendar_event_id") != event || k.eventStatus(event) != http.StatusNotFound {
		t.Fatalf("the booking was not removed from the calendar: %s", gone.Body)
	}
	newKey := k.moduleString(`SELECT event_key FROM lead_calendar_keys WHERE lead_id=$1`, lead)
	if newKey == "" || newKey == lead+":event" || !strings.HasPrefix(newKey, lead+":event:") {
		t.Fatalf("the lead did not get a new calendar key: %q", newKey)
	}
	if k.moduleCount(`SELECT count(*) FROM lead_calendar_events WHERE lead_id=$1`, lead) != 0 || k.moduleCount(`SELECT count(*) FROM lead_calendar_requests WHERE lead_id=$1`, lead) != 0 ||
		k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, lead) != 0 ||
		k.moduleCount(`SELECT count(*) FROM lead_calendar_removals WHERE lead_id=$1 AND calendar_event_id=$2 AND removed_by=$3`, lead, event, "user:"+k.Attorney.ID) != 1 {
		t.Fatal("the removal did not clear the saved calendar request with an audit row")
	}
	if len(k.abandoned(coretest.Staff)) != 0 || ctl.processor.Charges() != 1 || k.cardPayments(matter) != 1 {
		t.Fatal("a removed booking is still listed, or its payment changed")
	}
	replay := k.want(k.do(coretest.Staff, "POST", remove, "", nil), http.StatusOK)
	if replay.JSON["replayed"] != true || k.moduleCount(`SELECT count(*) FROM lead_calendar_removals WHERE lead_id=$1`, lead) != 1 || k.moduleString(`SELECT event_key FROM lead_calendar_keys WHERE lead_id=$1`, lead) != newKey {
		t.Fatalf("removing twice did more work: %s", replay.Body)
	}
	if none := k.want(k.do(coretest.Staff, "POST", finish, "", nil), http.StatusConflict); k.code(none) != "booking_not_saved" {
		t.Fatalf("a removed booking was finished: %s", none.Body)
	}

	// The client returns on the same lead, picks a time and continues. The stored
	// approval is used; no card is sent.
	events := k.events()
	start := k.publicBook(p, lead)
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
	fresh := k.moduleString(`SELECT calendar_event_id FROM bookings WHERE lead_id=$1`, lead)
	if paid.JSON["paid"] != true || fresh == "" || fresh == event || k.events() != events+1 || ctl.processor.Charges() != 1 || k.cardPayments(matter) != 1 {
		t.Fatalf("the returning client did not get one new event with one charge: charges=%d %s", ctl.processor.Charges(), paid.Body)
	}
	ev := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+fresh, nil)
	if !mustTime(k.str(ev, "starts_at")).Equal(mustTime(start)) || k.eventStatus(event) != http.StatusNotFound {
		t.Fatal("the new event is not at the client's new time, or the removed event came back")
	}
	if k.moduleCount(`SELECT count(*) FROM retry_requests WHERE method='POST' AND path='/api/v1/calendar-events' AND idempotency_key=$1`, newKey) != 1 {
		t.Fatal("the new event was not made under the lead's new key")
	}
	if len(k.abandoned(coretest.Staff)) != 0 {
		t.Fatal("a booked lead is listed as abandoned")
	}
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusOK)
	if k.events() != events+1 || ctl.processor.Charges() != 1 {
		t.Fatal("the client's repeat made another event or charge")
	}
}

// Finish booking and Remove from calendar both run under the lead's claim. While the
// claim is held, as it is during the client's own request, both are refused. When two
// people act at once exactly one of them changes the booking.
func TestAbandonedBookingTwoPeopleAtOnce(t *testing.T) {
	k, _, lead, event, ctl, now := abandonedBooking(t)
	finish, remove := "/api/leads/"+lead+"/finish-booking", "/api/leads/"+lead+"/remove-booking"
	*k.clock = now.Add(31 * time.Minute)
	ctx := context.Background()

	// Hold the lead's live claim the way a running request does.
	conn, err := k.ModuleDB("intake").Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext($1))`, "intake-live-call:public:"+lead); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{finish, remove} {
		if busy := k.want(k.do(coretest.Staff, "POST", path, "", nil), http.StatusConflict); k.code(busy) != "call_processing" {
			t.Fatalf("%s ran beside the lead's claim: %s", path, busy.Body)
		}
	}
	if k.eventStatus(event) != http.StatusOK || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 0 || k.moduleCount(`SELECT count(*) FROM lead_calendar_removals WHERE lead_id=$1`, lead) != 0 {
		t.Fatal("a refused action changed the booking")
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtext($1))`, "intake-live-call:public:"+lead); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	results := make([]coretest.Resp, 2)
	staffTok, attorneyTok := k.ctx(coretest.Staff, ""), k.ctx(coretest.Attorney, "")
	wg.Add(2)
	go func() { defer wg.Done(); results[0] = k.doTok(k.As(coretest.Staff), staffTok, "POST", finish, nil) }()
	go func() {
		defer wg.Done()
		results[1] = k.doTok(k.As(coretest.Attorney), attorneyTok, "POST", remove, nil)
	}()
	wg.Wait()
	finished, removed := results[0].Code == http.StatusOK, results[1].Code == http.StatusOK
	if finished == removed {
		t.Fatalf("want exactly one of the two to act: finish %d %s; remove %d %s", results[0].Code, results[0].Body, results[1].Code, results[1].Body)
	}
	loser := results[1]
	if removed {
		loser = results[0]
	}
	if loser.Code != http.StatusConflict {
		t.Fatalf("the other person was not told the booking changed: %d %s", loser.Code, loser.Body)
	}
	bookings := k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead)
	removals := k.moduleCount(`SELECT count(*) FROM lead_calendar_removals WHERE lead_id=$1`, lead)
	if finished && (bookings != 1 || removals != 0 || k.eventStatus(event) != http.StatusOK) {
		t.Fatal("the booking was finished and also removed")
	}
	if removed && (bookings != 0 || removals != 1 || k.eventStatus(event) != http.StatusNotFound) {
		t.Fatal("the booking was removed and also finished")
	}
	if ctl.processor.Charges() != 1 {
		t.Fatalf("the card was charged %d times", ctl.processor.Charges())
	}
}
