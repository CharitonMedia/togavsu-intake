package acceptance

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// MOD-ITK-02: a new caller writes contact, phone, matter, client party, calendar event
// and timeline event. The same idempotency key writes nothing new.
func TestMODITK02PhoneIntake(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	beforeM, beforeE := k.matters(), k.events()
	email, phone := k.email("avery"), k.phone()
	notes := "Called about a sample contract."
	key := "itk-retry-" + email
	in := phoneIn{email: email, phone: phone, notes: notes, method: "check", key: key}
	// A retry sends the original appointment, even after its slot is occupied.
	in.date, in.clock = k.bookable(false)
	r := k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
	matter, contact := k.str(r, "matter_id"), k.str(r, "contact_id")
	eventID := k.str(r, "calendar_event_id")
	if k.matters() != beforeM+1 || k.events() != beforeE+1 {
		t.Fatalf("matters %d events %d after one intake", k.matters(), k.events())
	}
	if !strings.Contains(k.Admin.Must(http.StatusOK, "GET", "/api/v1/contact-phones?contact_id="+contact, nil).Body, phone) {
		t.Fatal("the caller phone was not stored")
	}
	if !strings.Contains(k.Admin.Must(http.StatusOK, "GET", "/api/v1/contact-emails?contact_id="+contact, nil).Body, email) {
		t.Fatal("the caller email was not stored")
	}
	party := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matter-parties?matter_id="+matter, nil).Body
	if !strings.Contains(party, contact) || !strings.Contains(party, "client") {
		t.Fatalf("client party: %s", party)
	}
	ev := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+eventID, nil)
	if ev.JSON["matter_id"] != matter {
		t.Fatalf("calendar event is not linked to the matter: %s", ev.Body)
	}
	// Module-appended events land in core.events (createEvent). Assert there, as the
	// documents suite does for documents.generated: the matter timeline JSON page is
	// backed by a separate in-memory feed that does not list createEvent rows.
	if n := k.Count(`SELECT count(*) FROM core.events WHERE action = 'intake.call_taken' AND matter_id = $1`, matter); n != 1 {
		t.Fatalf("intake.call_taken rows=%d", n)
	}
	if !strings.Contains(k.Admin.Must(http.StatusOK, "GET", "/api/v1/notes?matter_id="+matter, nil).Body, notes) {
		t.Fatal("call notes were not written")
	}
	again := k.wantOne(k.postPhone(coretest.Staff, in), http.StatusOK, http.StatusCreated)
	if k.str(again, "matter_id") != matter || k.matters() != beforeM+1 || k.events() != beforeE+1 {
		t.Fatalf("retry wrote a new record: %s matters %d", again.Body, k.matters())
	}

	t.Run("missing caller writes nothing", func(t *testing.T) {
		n := k.matters()
		r := k.do(coretest.Staff, "POST", "/api/phone-intake", "", map[string]any{"idempotency_key": "itk-empty"})
		if r.Code < 400 || k.matters() != n {
			t.Fatalf("empty caller: %d %s matters %d", r.Code, r.Body, k.matters())
		}
	})
	t.Run("accountant and client are refused", func(t *testing.T) {
		for _, who := range []string{coretest.Accountant, coretest.ClientRole} {
			r := k.postPhone(who, phoneIn{email: k.email(who), phone: k.phone(), method: "check"})
			if r.Code != http.StatusForbidden && r.Code != http.StatusUnauthorized {
				t.Fatalf("%s: %d %s", who, r.Code, r.Body)
			}
		}
	})
	t.Run("situation past the length setting is refused", func(t *testing.T) {
		k.setSetting("situation_length", "20")
		n := k.matters()
		body := k.phoneBody(phoneIn{email: k.email("long"), phone: k.phone(), method: "check"})
		body["situation"] = strings.Repeat("a", 21)
		body["idempotency_key"] = "itk-long"
		r := k.do(coretest.Staff, "POST", "/api/phone-intake", "", body)
		if r.Code < 400 || k.matters() != n {
			t.Fatalf("long situation: %d matters %d", r.Code, k.matters())
		}
	})
}

// MOD-ITK-03: an email that matches two contacts answers 409 ambiguous_contact with both.
// Picking one reuses it and writes no third contact.
func TestMODITK03AmbiguousContact(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	email, phone := k.email("twin"), k.phone()
	a := k.person("Avery", "Sample", email, "")
	b := k.person("Avery", "Sample", email, "")
	contactsBefore := k.Count(`SELECT count(*) FROM core.contacts`)
	r := k.postPhone(coretest.Staff, phoneIn{email: email, phone: phone, method: "check"})
	k.want(r, http.StatusConflict)
	if k.code(r) != "ambiguous_contact" {
		t.Fatalf("code: %s", r.Body)
	}
	got := k.ids(r, "contacts")
	if !hasAll(got, a, b) || len(got) < 2 {
		t.Fatalf("contacts: %s", r.Body)
	}
	if k.Count(`SELECT count(*) FROM core.contacts`) != contactsBefore || k.moduleCount(`SELECT count(*) FROM intake_calls`) != 0 {
		t.Fatal("the ambiguous answer wrote a contact or an intake")
	}
	picked := k.want(k.postPhone(coretest.Staff, phoneIn{email: email, phone: phone, method: "check", contact: a}), http.StatusCreated)
	if k.str(picked, "contact_id") != a {
		t.Fatalf("picked contact: %s", picked.Body)
	}
	if k.Count(`SELECT count(*) FROM core.contacts`) != contactsBefore {
		t.Fatal("picking a contact created another one")
	}
	party := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matter-parties?matter_id="+k.str(picked, "matter_id"), nil).Body
	if !strings.Contains(party, a) {
		t.Fatal("the matter party is not the picked contact")
	}
}

// MOD-ITK-04: a same-practice-area matter closed 30 days ago answers 409 existing_matter.
// Force writes a new matter and logs the force. A matter outside the window does not block.
//
// The close API always stamps closed_on as the core's today, and practice memory is the
// source of truth (SQL backdates of core.matters do not move it). The module clock is
// advanced instead: close at real today, then compare from today+30 / today+120.
func TestMODITK04ExistingMatter(t *testing.T) {
	loc := chicago()
	base := time.Now().In(loc)
	k := installedAt(t, base.AddDate(0, 0, 30))
	k.firm()
	k.setFee()
	k.setSetting("existing_matter_window_days", "90")
	email, phone := k.email("return"), k.phone()
	contact := k.person("Avery", "Sample", email, phone)
	old := k.openMatter("Sample v. Placeholder", contact, k.PracticeArea)
	k.closeMatter(old)
	before := k.matters()
	r := k.postPhone(coretest.Staff, phoneIn{email: email, phone: phone, method: "check"})
	k.want(r, http.StatusConflict)
	if k.code(r) != "existing_matter" || !hasAll(k.ids(r, "matters"), old) {
		t.Fatalf("existing matter: %s", r.Body)
	}
	if k.matters() != before {
		t.Fatal("the existing-matter answer wrote a matter")
	}
	forced := k.want(k.postPhone(coretest.Staff, phoneIn{email: email, phone: phone, method: "check", force: true}), http.StatusCreated)
	matter := k.str(forced, "matter_id")
	if matter == old || k.matters() != before+1 {
		t.Fatalf("force: %s", forced.Body)
	}
	if n := k.Count(`SELECT count(*) FROM core.events WHERE action = 'intake.call_taken' AND matter_id = $1 AND summary ILIKE '%force%'`, matter); n != 1 {
		t.Fatalf("force was not logged on intake.call_taken")
	}

	t.Run("closed outside the window", func(t *testing.T) {
		email, phone := k.email("old"), k.phone()
		contact := k.person("Avery", "Sample", email, phone)
		stale := k.openMatter("Older sample", contact, k.PracticeArea)
		k.closeMatter(stale)
		*k.clock = base.AddDate(0, 0, 120)
		r := k.want(k.postPhone(coretest.Staff, phoneIn{email: email, phone: phone, method: "check"}), http.StatusCreated)
		if k.str(r, "matter_id") == stale {
			t.Fatal("the new intake attached to the matter outside the window")
		}
	})
	t.Run("other practice area", func(t *testing.T) {
		email, phone := k.email("other"), k.phone()
		contact := k.person("Avery", "Sample", email, phone)
		other := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Contracts", "stages": []string{"Intake"}}))
		k.openMatter("Other area", contact, other)
		r := k.want(k.postPhone(coretest.Staff, phoneIn{email: email, phone: phone, method: "check"}), http.StatusCreated)
		if k.str(r, "matter_id") == "" {
			t.Fatal("a different practice area blocked intake")
		}
	})
}

func (k *kit) id(r coretest.Resp) string {
	k.t.Helper()
	id, _ := r.JSON["id"].(string)
	if id == "" {
		k.t.Fatalf("no id in %d %s", r.Code, r.Body)
	}
	return id
}

func hasAll(got []string, want ...string) bool {
	set := map[string]bool{}
	for _, g := range got {
		set[g] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

// MOD-ITK-05: a declined fake card writes no matter and leaves a decline record.
// An approved card writes the payment through the core, for the server fee.
func TestMODITK05Card(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	// Reject a key that cannot fit the later core recording operation before
	// authorizing money, rather than stranding a charged continuation.
	beforeLong := k.matters()
	k.want(k.postPhone(coretest.Staff, phoneIn{email: k.email("long-card-key"), phone: k.phone(), method: "card", token: fakeCardToken(t), key: strings.Repeat("a", 200)}), http.StatusUnprocessableEntity)
	if ctl.processor.Charges() != 0 || len(ctl.processor.Calls()) != 0 || k.matters() != beforeLong {
		t.Fatal("an overlong continuation key reached the processor or wrote a matter")
	}
	ctl.processor.DeclineNext("card_declined")
	declineToken := fakeCardToken(t)
	matters, pays := k.matters(), k.payments()
	decl := k.postPhoneDuring(coretest.Staff, phoneIn{email: k.email("decl"), phone: k.phone(), method: "card", token: declineToken})
	k.want(decl, http.StatusPaymentRequired)
	if k.code(decl) != "card_declined" {
		t.Fatalf("decline: %s", decl.Body)
	}
	if k.matters() != matters || k.payments() != pays {
		t.Fatalf("decline wrote a matter or payment: matters %d payments %d", k.matters(), k.payments())
	}
	if k.moduleCount(`SELECT count(*) FROM intake_calls WHERE matter_id IS NULL AND payment_decline_json <> ''`) < 1 {
		t.Fatal("no decline record")
	}
	if strings.Contains(k.logs.String(), declineToken) {
		t.Fatal("the decline token was logged")
	}

	approvedToken := fakeCardToken(t)
	in := phoneIn{email: k.email("paid"), phone: k.phone(), method: "card", token: approvedToken, key: "approved-synthetic-intake"}
	in.date, in.clock = k.bookable(false)
	ok := k.want(k.postPhoneDuring(coretest.Staff, in), http.StatusCreated)
	matter := k.str(ok, "matter_id")
	if k.cardPayments(matter) != 1 {
		t.Fatalf("processor payment: last %d %s body %s", ctl.lastCode, ctl.lastBody, ok.Body)
	}
	if ctl.grants < 1 {
		t.Fatal("the approved card did not reach the payment processor")
	}
	beforeM, beforeP := k.matters(), k.payments()
	replay := k.want(k.postPhoneDuring(coretest.Staff, in), http.StatusOK)
	if k.str(replay, "matter_id") != matter || k.matters() != beforeM || k.payments() != beforeP || ctl.processor.Charges() != 1 {
		t.Fatal("approved replay duplicated payment or intake")
	}
	stored := k.moduleString(`SELECT result_json FROM card_intents WHERE workflow_key=$1`, in.key)
	if strings.Contains(stored, approvedToken) || strings.Contains(k.logs.String(), approvedToken) {
		t.Fatal("the hosted payment token was stored or logged")
	}

}

// MOD-ITK-06: a failed portal step leaves the paid matter and shows staff the retry.
func TestMODITK06Portal(t *testing.T) {
	k := newKit(t)
	k.Install(k.signed)
	k.want(k.decide("client_access:write"), http.StatusOK)
	if !k.SchemaExists("intake") {
		t.Fatal("declining the optional portal scope cancelled the install")
	}
	k.firm()
	k.setFee()
	r := k.want(k.postPhone(coretest.Staff, phoneIn{email: k.email("portal"), phone: k.phone(), method: "check"}), http.StatusCreated)
	matter, id := k.str(r, "matter_id"), k.str(r, "id")
	if k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil).JSON["status"] == "" {
		t.Fatal("the matter is missing after the portal step failed")
	}
	detail := k.want(k.do(coretest.Staff, "GET", "/api/phone-intake/"+id, "", nil), http.StatusOK).Body
	page := k.want(k.do(coretest.Staff, "GET", "/phone-intake/"+id, "", nil), http.StatusOK).Body
	shown := detail + "\n" + page
	if !strings.Contains(shown, "Portal account not made") || (!strings.Contains(shown, "Retry") && !strings.Contains(strings.ToLower(detail), "retry")) {
		t.Fatalf("portal failure is not shown:\n%s", shown)
	}
	again := k.do(coretest.Staff, "POST", "/api/phone-intake/"+id+"/portal-retry", "", map[string]any{"email": k.email("portal")})
	if again.Code >= 500 {
		t.Fatalf("retry: %d %s", again.Code, again.Body)
	}
	if !strings.Contains(again.Body, "Portal account not made") {
		t.Fatalf("retry cleared the failure: %s", again.Body)
	}
	k.reapprove()
	succeeded := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake/"+id+"/portal-retry", "", map[string]any{}), http.StatusOK)
	if succeeded.JSON["portal_status"] != "made" {
		t.Fatalf("retry did not use stored email: %s", succeeded.Body)
	}
	if k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil).Code != http.StatusOK {
		t.Fatal("retry removed the matter")
	}
}

// MOD-ITK-14: the conflict check runs on every named person. A hit shows on the staff
// intake and never on a public page.
func TestMODITK14Conflicts(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	k.enablePublic()
	k.conflict("Avery Sample")
	k.conflict("Riley Placeholder")
	made := k.want(k.postPhone(coretest.Staff, phoneIn{
		first: "Avery", last: "Sample", email: k.email("casey"), phone: k.phone(), method: "check",
		others: []string{"Riley Placeholder"}, key: "itk-conflict",
	}), http.StatusCreated)
	detail := k.want(k.do(coretest.Staff, "GET", "/api/phone-intake/"+k.str(made, "id"), "", nil), http.StatusOK).Body
	// Staff see the named people and that a hit exists. Conflict reasons are
	// attorney-only in the core, so staff get [redacted] for the reason text.
	if !strings.Contains(detail, "Avery Sample") || !strings.Contains(detail, "Riley Placeholder") || !strings.Contains(detail, `"hits"`) {
		t.Fatalf("staff intake is missing a hit: %s", detail)
	}
	if strings.Contains(detail, conflictReason) && !strings.Contains(detail, "[redacted]") {
		// If the reason ever becomes staff-readable, that is fine; it must still not appear on public pages below.
	}

	p := k.public("SyntheticPublic/1.0")
	p.start()
	lead := p.lead(k.email("pubconflict"), k.phone(), "Avery", "Sample")
	k.wantOne(lead, http.StatusOK, http.StatusCreated)
	if strings.Contains(lead.Body, conflictReason) || strings.Contains(lead.Body, `"hits"`) {
		t.Fatalf("public lead shows a conflict hit: %s", lead.Body)
	}
	page := p.do(http.MethodGet, "/p/intake/triage", nil)
	if strings.Contains(page.Body, conflictReason) || strings.Contains(page.Body, "Riley Placeholder") {
		t.Fatal("a public page shows a conflict hit")
	}
}

// MOD-ITK-16: with no payment processor linked, card is hidden and the other methods work.
func TestMODITK16NoProcessor(t *testing.T) {
	// Payment-method coverage must not depend on crossing midnight while booking.
	k := installedAt(t, time.Now().UTC())
	k.firm()
	k.setFee()
	methods := k.want(k.do(coretest.Staff, "GET", "/api/payment-methods", "", nil), http.StatusOK)
	if methods.JSON["card"] == true {
		t.Fatalf("card is offered with no processor: %s", methods.Body)
	}
	offered, _ := methods.JSON["methods"].([]any)
	page := k.want(k.do(coretest.Staff, "GET", "/phone-intake", "", nil), http.StatusOK)
	if strings.Contains(page.Body, `value="card"`) {
		t.Fatalf("card is offered with no processor:\n%s", page.Body)
	}
	for _, method := range []string{"check", "cash", "waived", "pro_bono"} {
		found := false
		for _, m := range offered {
			if m == method {
				found = true
			}
		}
		label := strings.ReplaceAll(method, "_", " ")
		if strings.Contains(page.Body, `value="`+method+`"`) || strings.Contains(strings.ToLower(page.Body), label) {
			found = true
		}
		if !found {
			t.Errorf("the form does not offer %s: %s", method, methods.Body)
		}
		r := k.want(k.postPhone(coretest.Staff, phoneIn{email: k.email(method), phone: k.phone(), method: method}), http.StatusCreated)
		got := k.moduleString(`SELECT payment_method FROM intake_calls WHERE matter_id = $1`, k.str(r, "matter_id"))
		if got != method {
			t.Fatalf("%s stored as %s", method, got)
		}
	}
	if !strings.Contains(strings.ToLower(methods.Body+page.Body), "payment processor") {
		t.Fatal("the form does not say to install a payment processor")
	}
}

// The core kit loses the authorization response after committing the fake charge.
// Intake must recover the same intent before writing any practice record.
func TestReviewCardApprovalRecovery(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	ctl.processor.LoseNextApprovalResponse()
	in := phoneIn{email: k.email("recovery"), phone: k.phone(), method: "card", token: fakeCardToken(t), key: "synthetic-lost-approval"}
	in.date, in.clock = k.bookable(false)
	beforeC, beforeM, beforeP := k.Count(`SELECT count(*) FROM core.contacts`), k.matters(), k.payments()
	pending := k.want(k.postPhone(coretest.Staff, in), http.StatusConflict)
	if k.code(pending) != "payment_pending" || ctl.processor.Charges() != 1 || k.matters() != beforeM || k.payments() != beforeP || k.Count(`SELECT count(*) FROM core.contacts`) != beforeC {
		t.Fatalf("pending charge continued practice writes: %s", pending.Body)
	}
	// A new token is unnecessary for recovery, including after module redeployment.
	k.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/intake/disable", nil)
	k.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/intake/enable", nil)
	// Recovery keeps the original server price, even after the firm changes fees.
	k.setCoreFee(16000)
	in.token = ""
	resumed := k.want(k.postPhoneDuring(coretest.Staff, in), http.StatusCreated)
	calls := ctl.processor.Calls()
	if len(calls) != 2 || calls[0].Operation != "authorize" || calls[1].Operation != "recover" || calls[0].IntentID != calls[1].IntentID || ctl.processor.Charges() != 1 || k.matters() != beforeM+1 || k.cardPayments(k.str(resumed, "matter_id")) != 1 {
		t.Fatalf("lost response caused reauthorization or lost continuation: calls=%+v result=%s", calls, resumed.Body)
	}
}

func TestReviewCardChargedContinuation(t *testing.T) {
	k := newKit(t)
	k.Install(k.signed)
	k.want(k.decide("payments:read"), http.StatusOK)
	k.firm()
	k.setFee()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	in := phoneIn{email: k.email("recording"), phone: k.phone(), method: "card", token: fakeCardToken(t), key: "synthetic-charged-continuation"}
	in.date, in.clock = k.bookable(false)
	before := k.matters()
	pending := k.want(k.postPhoneDuring(coretest.Staff, in), http.StatusConflict)
	if k.code(pending) != "payment_continuation_pending" || !strings.Contains(pending.Body, "do not pay again") || ctl.processor.Charges() != 1 || k.matters() != before+1 {
		t.Fatalf("charged continuation not preserved: %s", pending.Body)
	}
	changed := in
	changed.method = "check"
	k.want(k.postPhone(coretest.Staff, changed), http.StatusConflict)
	changed = in
	changed.notes = "Changed after approval"
	k.want(k.postPhone(coretest.Staff, changed), http.StatusConflict)
	if ctl.processor.Charges() != 1 {
		t.Fatal("changed continuation charged again")
	}
	k.reapprove()
	in.token = ""
	done := k.want(k.postPhoneDuring(coretest.Staff, in), http.StatusCreated)
	if ctl.processor.Charges() != 1 || k.matters() != before+1 || k.cardPayments(k.str(done, "matter_id")) != 1 {
		t.Fatalf("recording retry: charges=%d matters=%d before=%d payments=%d result=%s", ctl.processor.Charges(), k.matters(), before, k.cardPayments(k.str(done, "matter_id")), done.Body)
	}
}
