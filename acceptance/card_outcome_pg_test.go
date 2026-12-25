package acceptance

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// A built-in LawPay card attempt with no final answer, settled by an admin who checked
// LawPay. Against the real core, for staff intakes and public leads.

// lawPayKit is a firm on built-in LawPay whose next charge answer can be lost after
// core processed it. That leaves the attempt with no final answer.
func lawPayKit(t *testing.T) (*kit, *lostLawPayResponse) {
	t.Helper()
	transport := &lostLawPayResponse{}
	k := newKit(t)
	k.coreHTTP = &http.Client{Transport: transport}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	return k, transport
}

// pendingStaffCard starts a staff card intake whose LawPay answer is lost.
func (k *kit) pendingStaffCard(transport *lostLawPayResponse, key, label string) (phoneIn, string) {
	k.t.Helper()
	in := phoneIn{key: key, email: k.email(label), phone: k.phone(), method: "card", token: fakeCardToken(k.t)}
	before := len(k.LawPay.Charges())
	transport.charge.Store(true)
	lost := k.postPhone(coretest.Staff, in)
	if lost.Code < http.StatusBadRequest || len(k.LawPay.Charges()) != before+1 {
		k.t.Fatalf("the card answer was not lost after one charge: %d %s", lost.Code, lost.Body)
	}
	for _, e := range k.unfinished(coretest.Admin) {
		if e.Key == key {
			if e.Card != "pending" || e.CanDismiss {
				k.t.Fatalf("the unanswered card is not shown as pending: %+v", e)
			}
			return in, e.ID
		}
	}
	k.t.Fatalf("the intake %s is not in the Unfinished list", key)
	return in, ""
}

func (k *kit) outcome(who, path, outcome, transaction string) coretest.Resp {
	k.t.Helper()
	body := map[string]any{"outcome": outcome}
	if transaction != "" {
		body["lawpay_transaction_id"] = transaction
	}
	return k.do(who, "POST", path, "", body)
}

// confirmedPayments counts the completed card payments on the matter that carry the
// LawPay transaction ID as their reference.
func (k *kit) confirmedPayments(matter, transaction string) int {
	k.t.Helper()
	return k.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND method='card' AND status='completed' AND amount_cents=$2 AND reference_number=$3`, matter, feeCents, transaction)
}

func (k *kit) matterPayments(matter string) int {
	k.t.Helper()
	return k.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1`, matter)
}

func TestLawPayOutcomeStaffNoCharge(t *testing.T) {
	k, transport := lawPayKit(t)
	in, id := k.pendingStaffCard(transport, "synthetic-outcome-no-charge", "no-charge")
	path := "/api/phone-intake/unfinished/" + id + "/card-outcome"
	charges := len(k.LawPay.Charges())

	// Nobody else can take it over, and the refusal points at the admin action.
	retry := in
	retry.token = ""
	refused := k.want(k.postPhone(coretest.Attorney, retry), http.StatusConflict)
	if k.code(refused) != "workflow_adoption_card_pending" || !strings.Contains(refused.Body, "Ask an admin to check LawPay") || strings.Contains(refused.Body, "staff member who started") {
		t.Fatalf("the takeover refusal does not name the admin action: %s", refused.Body)
	}
	home := k.want(k.do(coretest.Admin, "GET", "/home", "", nil), http.StatusOK)
	if !strings.Contains(home.Body, "LawPay shows no charge") || !strings.Contains(home.Body, "LawPay shows the charge") || !strings.Contains(home.Body, path) {
		t.Fatal("the Unfinished list does not offer the admin the LawPay outcome action")
	}
	staffHome := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
	if strings.Contains(staffHome.Body, path) || !strings.Contains(staffHome.Body, "Ask an admin to check LawPay") {
		t.Fatal("a staff member is offered the admin action, or is not told to ask an admin")
	}

	// Only an admin may record an outcome.
	for _, who := range []string{coretest.Staff, coretest.Attorney} {
		k.want(k.outcome(who, path, "no_charge", ""), http.StatusForbidden)
		k.want(k.outcome(who, path, "charged", "synthetic-txn-refused"), http.StatusForbidden)
	}
	k.want(k.outcome(coretest.Admin, path, "charged", ""), http.StatusUnprocessableEntity)
	k.want(k.outcome(coretest.Admin, path, "unsure", ""), http.StatusUnprocessableEntity)
	if k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1`, in.key) != 0 || k.moduleCount(`SELECT count(*) FROM card_rejections WHERE workflow_key=$1`, in.key) != 0 {
		t.Fatal("a refused request changed the card attempt")
	}

	closed := k.want(k.outcome(coretest.Admin, path, "no_charge", ""), http.StatusOK)
	if closed.JSON["replayed"] == true || k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1 AND outcome='no_charge' AND transaction_id='' AND resolved_by=$2 AND amount_cents=$3`, in.key, "user:"+k.Admin.ID, feeCents) != 1 ||
		k.moduleCount(`SELECT count(*) FROM card_rejections WHERE workflow_key=$1 AND code='admin_no_charge'`, in.key) != 1 {
		t.Fatalf("the no-charge outcome was not saved with its audit: %s", closed.Body)
	}
	// A repeated submit answers the saved outcome; a different outcome is refused.
	again := k.want(k.outcome(coretest.Admin, path, "no_charge", ""), http.StatusOK)
	changed := k.want(k.outcome(coretest.Admin, path, "charged", "synthetic-txn-late"), http.StatusConflict)
	if again.JSON["replayed"] != true || k.code(changed) != "card_outcome_recorded" || k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1`, in.key) != 1 ||
		k.moduleCount(`SELECT count(*) FROM card_confirmed_charges WHERE workflow_key=$1`, in.key) != 0 {
		t.Fatalf("a repeated submit was not a replay, or the outcome changed: %s %s", again.Body, changed.Body)
	}
	var entry unfinishedEntry
	for _, e := range k.unfinished(coretest.Admin) {
		if e.Key == in.key {
			entry = e
		}
	}
	if entry.Card != "none" || !entry.CanDismiss {
		t.Fatalf("the closed attempt still blocks the intake: %+v", entry)
	}
	page := k.want(k.do(coretest.Attorney, "GET", "/phone-intake?unfinished="+id, "", nil), http.StatusOK)
	if strings.Contains(page.Body, `data-card-sent="true"`) || !strings.Contains(page.Body, "closed the last card attempt with no charge") || !strings.Contains(page.Body, `name="idempotency_key" value="`+in.key+`"`) {
		t.Fatal("the form for the closed attempt would not take a new card, or changed its key")
	}

	// The old token is never sent again, by anyone.
	for _, who := range []string{coretest.Staff, coretest.Attorney} {
		old := k.want(k.postPhone(who, in), http.StatusPaymentRequired)
		if k.code(old) != "card_rejected" || len(k.LawPay.Charges()) != charges {
			t.Fatalf("the closed attempt's token was sent again: %s", old.Body)
		}
	}
	// A new card under the same key finishes the intake with one charge and one payment.
	fresh := in
	fresh.token = fakeCardToken(t)
	done := k.want(k.postPhone(coretest.Attorney, fresh), http.StatusCreated)
	if len(k.LawPay.Charges()) != charges+1 || k.matterPayments(k.str(done, "matter_id")) != 1 || k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, in.key) != 0 {
		t.Fatalf("a new card did not finish the intake with one charge and one payment: %s", done.Body)
	}

	// Another payment method, by another person, under the same key.
	check, checkID := k.pendingStaffCard(transport, "synthetic-outcome-then-check", "then-check")
	charges = len(k.LawPay.Charges())
	k.want(k.outcome(coretest.Admin, "/api/phone-intake/unfinished/"+checkID+"/card-outcome", "no_charge", ""), http.StatusOK)
	check.method, check.token = "check", ""
	paid := k.want(k.postPhone(coretest.Attorney, check), http.StatusCreated)
	matter := k.str(paid, "matter_id")
	if len(k.LawPay.Charges()) != charges || k.matterPayments(matter) != 1 || k.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND method='check'`, matter) != 1 ||
		k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, check.key) != 0 {
		t.Fatalf("the intake was not finished by check with no card sent: %s", paid.Body)
	}

	// Or the admin dismisses it.
	gone, goneID := k.pendingStaffCard(transport, "synthetic-outcome-then-dismiss", "then-dismiss")
	pending := k.want(k.do(coretest.Admin, "POST", "/api/phone-intake/unfinished/"+goneID+"/dismiss", "", nil), http.StatusConflict)
	if k.code(pending) != "unfinished_card_pending" || !strings.Contains(pending.Body, "Check LawPay") {
		t.Fatalf("an unanswered card was dismissed, or the refusal does not name the action: %s", pending.Body)
	}
	k.want(k.outcome(coretest.Admin, "/api/phone-intake/unfinished/"+goneID+"/card-outcome", "no_charge", ""), http.StatusOK)
	k.want(k.do(coretest.Admin, "POST", "/api/phone-intake/unfinished/"+goneID+"/dismiss", "", nil), http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, gone.key) != 0 {
		t.Fatal("the dismissed intake is still listed")
	}
}

func TestLawPayOutcomeStaffCharged(t *testing.T) {
	k, transport := lawPayKit(t)
	in, id := k.pendingStaffCard(transport, "synthetic-outcome-charged", "charged")
	other, otherID := k.pendingStaffCard(transport, "synthetic-outcome-charged-other", "charged-other")
	path, otherPath := "/api/phone-intake/unfinished/"+id+"/card-outcome", "/api/phone-intake/unfinished/"+otherID+"/card-outcome"
	charges := len(k.LawPay.Charges())
	const txn = "synthetic-lawpay-txn-0001"

	saved := k.want(k.outcome(coretest.Admin, path, "charged", " "+txn+" "), http.StatusOK)
	if k.str(saved, "lawpay_transaction_id") != txn || k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1 AND outcome='charged' AND transaction_id=$2 AND resolved_by=$3 AND amount_cents=$4`, in.key, txn, "user:"+k.Admin.ID, feeCents) != 1 ||
		k.moduleCount(`SELECT count(*) FROM card_confirmed_charges WHERE workflow_key=$1 AND transaction_id=$2`, in.key, txn) != 1 {
		t.Fatalf("the confirmed charge was not saved with its audit: %s", saved.Body)
	}
	again := k.want(k.outcome(coretest.Admin, path, "charged", txn), http.StatusOK)
	changed := k.want(k.outcome(coretest.Admin, path, "no_charge", ""), http.StatusConflict)
	if again.JSON["replayed"] != true || k.code(changed) != "card_outcome_recorded" || k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1`, in.key) != 1 {
		t.Fatalf("a repeated submit was not a replay, or the outcome changed: %s %s", again.Body, changed.Body)
	}
	// The same ID cannot be the charge of another intake.
	held := k.want(k.outcome(coretest.Admin, otherPath, "charged", txn), http.StatusConflict)
	if k.code(held) != "transaction_in_use" {
		t.Fatalf("a transaction ID held by another intake was accepted: %s", held.Body)
	}
	var entry unfinishedEntry
	for _, e := range k.unfinished(coretest.Admin) {
		if e.Key == in.key {
			entry = e
		}
	}
	if entry.Card != "approved" || entry.CanDismiss {
		t.Fatalf("the confirmed charge is not shown as approved: %+v", entry)
	}
	page := k.want(k.do(coretest.Attorney, "GET", "/phone-intake?unfinished="+id, "", nil), http.StatusOK)
	if !strings.Contains(page.Body, `data-card-sent="true"`) {
		t.Fatal("the form for a confirmed charge would collect a card")
	}

	// Another person finishes it. No card is sent, even when one is offered.
	finish := in
	finish.token = fakeCardToken(t)
	done := k.want(k.postPhone(coretest.Attorney, finish), http.StatusCreated)
	matter := k.str(done, "matter_id")
	if len(k.LawPay.Charges()) != charges || k.matterPayments(matter) != 1 || k.confirmedPayments(matter, txn) != 1 || k.str(done, "payment_id") == "" {
		t.Fatalf("finishing did not record one card payment with the LawPay reference and no charge: %s", done.Body)
	}
	replay := k.want(k.postPhone(coretest.Attorney, finish), http.StatusOK)
	if len(k.LawPay.Charges()) != charges || k.matterPayments(matter) != 1 || k.str(replay, "payment_id") != k.str(done, "payment_id") {
		t.Fatal("a retry of the finished intake recorded a second payment")
	}
	if k.moduleCount(`SELECT count(*) FROM call_drafts WHERE workflow_key=$1`, in.key) != 0 {
		t.Fatal("the finished intake is still listed as unfinished")
	}

	// Now the ID is on a core payment: still refused for another intake.
	used := k.want(k.outcome(coretest.Admin, otherPath, "charged", txn), http.StatusConflict)
	if k.code(used) != "transaction_in_use" || k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1`, other.key) != 0 {
		t.Fatalf("a transaction ID already on a payment was accepted: %s", used.Body)
	}
	k.want(k.outcome(coretest.Admin, otherPath, "charged", "synthetic-lawpay-txn-0002"), http.StatusOK)
}

// pendingLeadCard is a public lead whose LawPay answer was lost.
func (k *kit) pendingLeadCard(transport *lostLawPayResponse, label string) (*pub, string, string) {
	k.t.Helper()
	p := k.public("SyntheticOutcome/" + label)
	p.start()
	lead := k.str(k.want(p.lead(k.email(label), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	k.publicBook(p, lead)
	token := fakeCardToken(k.t)
	before := len(k.LawPay.Charges())
	transport.charge.Store(true)
	lost := p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token))
	if lost.Code < http.StatusBadRequest || len(k.LawPay.Charges()) != before+1 {
		k.t.Fatalf("the public card answer was not lost after one charge: %d %s", lost.Code, lost.Body)
	}
	return p, lead, token
}

type leadCardEntry struct {
	Lead        string `json:"lead_id"`
	State       string `json:"state"`
	CanRecord   bool   `json:"can_record_card_outcome"`
	Transaction string `json:"lawpay_transaction_id"`
	Amount      int    `json:"amount_cents"`
}

func (k *kit) leadCard(who, lead string) (leadCardEntry, bool) {
	k.t.Helper()
	var out struct {
		Rows []leadCardEntry `json:"lead_cards"`
	}
	k.decode(k.want(k.do(who, "GET", "/api/lead-cards", "", nil), http.StatusOK), &out)
	for _, row := range out.Rows {
		if row.Lead == lead {
			return row, true
		}
	}
	return leadCardEntry{}, false
}

func TestLawPayOutcomePublicNoCharge(t *testing.T) {
	k, transport := lawPayKit(t)
	p, lead, token := k.pendingLeadCard(transport, "public-no-charge")
	path := "/api/leads/" + lead + "/card-outcome"
	charges := len(k.LawPay.Charges())

	admin, ok := k.leadCard(coretest.Admin, lead)
	staff, staffOK := k.leadCard(coretest.Staff, lead)
	if !ok || !staffOK || admin.State != "pending" || !admin.CanRecord || staff.CanRecord || admin.Amount != feeCents {
		t.Fatalf("the unanswered public card is not listed, or a staff member may settle it: %+v %+v", admin, staff)
	}
	leadPage := k.want(k.do(coretest.Admin, "GET", "/lead?lead="+lead, "", nil), http.StatusOK)
	home := k.want(k.do(coretest.Admin, "GET", "/home", "", nil), http.StatusOK)
	if !strings.Contains(leadPage.Body, path) || !strings.Contains(leadPage.Body, "LawPay shows no charge") || !strings.Contains(home.Body, path) {
		t.Fatal("the lead page or the Unfinished list does not offer the admin the LawPay outcome action")
	}
	staffPage := k.want(k.do(coretest.Staff, "GET", "/lead?lead="+lead, "", nil), http.StatusOK)
	if strings.Contains(staffPage.Body, path) || !strings.Contains(staffPage.Body, "Ask an admin to check LawPay") {
		t.Fatal("a staff member is offered the admin action on the lead, or is not told to ask an admin")
	}
	for _, who := range []string{coretest.Staff, coretest.Attorney} {
		k.want(k.outcome(who, path, "no_charge", ""), http.StatusForbidden)
	}
	if k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1`, "public:"+lead) != 0 {
		t.Fatal("a refused request changed the card attempt")
	}

	k.want(k.outcome(coretest.Admin, path, "no_charge", ""), http.StatusOK)
	again := k.want(k.outcome(coretest.Admin, path, "no_charge", ""), http.StatusOK)
	if again.JSON["replayed"] != true || k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1 AND outcome='no_charge' AND resolved_by=$2`, "public:"+lead, "user:"+k.Admin.ID) != 1 {
		t.Fatalf("the no-charge outcome was not saved once with its audit: %s", again.Body)
	}
	if _, listed := k.leadCard(coretest.Admin, lead); listed {
		t.Fatal("the closed attempt is still listed")
	}

	// The client's old token is never sent again. A new card books the consult.
	old := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusPaymentRequired)
	if k.code(old) != "card_rejected" || len(k.LawPay.Charges()) != charges {
		t.Fatalf("the closed attempt's token was sent again: %s", old.Body)
	}
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusCreated)
	matter := k.str(paid, "matter_id")
	if len(k.LawPay.Charges()) != charges+1 || k.matterPayments(matter) != 1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 {
		t.Fatalf("the returning client was not booked with one new charge and one payment: %s", paid.Body)
	}
}

func TestLawPayOutcomePublicCharged(t *testing.T) {
	k, transport := lawPayKit(t)
	p, lead, token := k.pendingLeadCard(transport, "public-charged")
	path, finish := "/api/leads/"+lead+"/card-outcome", "/api/leads/"+lead+"/finish-booking"
	charges := len(k.LawPay.Charges())
	const txn = "synthetic-lawpay-txn-public-1"

	// Nothing to finish until an admin records what LawPay shows.
	early := k.want(k.do(coretest.Attorney, "POST", finish, "", nil), http.StatusConflict)
	if k.code(early) != "booking_not_saved" {
		t.Fatalf("a lead with an unanswered card was finished: %s", early.Body)
	}
	k.want(k.outcome(coretest.Attorney, path, "charged", txn), http.StatusForbidden)
	k.want(k.outcome(coretest.Admin, path, "charged", txn), http.StatusOK)
	again := k.want(k.outcome(coretest.Admin, path, "charged", txn), http.StatusOK)
	if again.JSON["replayed"] != true || k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1 AND outcome='charged' AND transaction_id=$2 AND resolved_by=$3`, "public:"+lead, txn, "user:"+k.Admin.ID) != 1 {
		t.Fatalf("the confirmed charge was not saved once with its audit: %s", again.Body)
	}
	card, listed := k.leadCard(coretest.Attorney, lead)
	if !listed || card.State != "charge_confirmed" || card.Transaction != txn || card.CanRecord {
		t.Fatalf("the confirmed charge is not listed for finishing: %+v", card)
	}
	leadPage := k.want(k.do(coretest.Attorney, "GET", "/lead?lead="+lead, "", nil), http.StatusOK)
	if !strings.Contains(leadPage.Body, finish) || !strings.Contains(leadPage.Body, "No card is sent.") {
		t.Fatal("the lead page does not offer Finish booking for the confirmed charge")
	}

	// The client's own retry cannot record the payment and sends no card.
	client := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusConflict)
	if len(k.LawPay.Charges()) != charges || k.payments() != 0 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 0 {
		t.Fatalf("the client's retry sent the card or recorded a payment: %s", client.Body)
	}

	done := k.want(k.do(coretest.Attorney, "POST", finish, "", nil), http.StatusOK)
	matter := k.str(done, "matter_id")
	if len(k.LawPay.Charges()) != charges || k.matterPayments(matter) != 1 || k.confirmedPayments(matter, txn) != 1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 ||
		k.moduleCount(`SELECT count(*) FROM leads WHERE id=$1 AND paid=true`, lead) != 1 {
		t.Fatalf("finishing did not book the consult with one card payment and no charge: %s", done.Body)
	}
	// A second person finishing, or the same one again, records nothing more.
	for _, who := range []string{coretest.Staff, coretest.Attorney} {
		replay := k.want(k.do(who, "POST", finish, "", nil), http.StatusOK)
		if replay.JSON["replayed"] != true {
			t.Fatalf("a repeated finish was not a replay: %s", replay.Body)
		}
	}
	if len(k.LawPay.Charges()) != charges || k.matterPayments(matter) != 1 || k.events() != 1 {
		t.Fatal("a repeated finish recorded a second payment or event")
	}
	if _, listed := k.leadCard(coretest.Admin, lead); listed {
		t.Fatal("the finished lead is still listed")
	}
}

// Two admins settle the same attempt at once with different outcomes: one is saved.
func TestLawPayOutcomeTwoAdminsAtOnce(t *testing.T) {
	k, transport := lawPayKit(t)
	in, id := k.pendingStaffCard(transport, "synthetic-outcome-two-admins", "two-admins")
	path := "/api/phone-intake/unfinished/" + id + "/card-outcome"
	ctx := context.Background()

	// While the intake's claim is held, as by a running save, neither outcome is taken.
	conn, err := k.ModuleDB("intake").Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext($1))`, "intake-live-call:"+in.key); err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []string{"no_charge", "charged"} {
		if busy := k.want(k.outcome(coretest.Admin, path, outcome, "synthetic-txn-busy"), http.StatusConflict); k.code(busy) != "call_processing" {
			t.Fatalf("an outcome was recorded beside the intake's claim: %s", busy.Body)
		}
	}
	if k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1`, in.key) != 0 {
		t.Fatal("a refused outcome was saved")
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtext($1))`, "intake-live-call:"+in.key); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	results := make([]coretest.Resp, 2)
	first, second := k.ctx(coretest.Admin, ""), k.ctx(coretest.Admin, "")
	wg.Add(2)
	go func() {
		defer wg.Done()
		results[0] = k.doTok(k.As(coretest.Admin), first, "POST", path, map[string]any{"outcome": "no_charge"})
	}()
	go func() {
		defer wg.Done()
		results[1] = k.doTok(k.As(coretest.Admin), second, "POST", path, map[string]any{"outcome": "charged", "lawpay_transaction_id": "synthetic-lawpay-txn-race"})
	}()
	wg.Wait()
	closed, charged := results[0].Code == http.StatusOK, results[1].Code == http.StatusOK
	if closed == charged {
		t.Fatalf("want exactly one outcome saved: no charge %d %s; charged %d %s", results[0].Code, results[0].Body, results[1].Code, results[1].Body)
	}
	loser := results[1]
	if charged {
		loser = results[0]
	}
	if loser.Code != http.StatusConflict || (k.code(loser) != "call_processing" && k.code(loser) != "card_outcome_recorded") {
		t.Fatalf("the other admin was not told the attempt was being settled: %d %s", loser.Code, loser.Body)
	}
	rejections := k.moduleCount(`SELECT count(*) FROM card_rejections WHERE workflow_key=$1`, in.key)
	confirmed := k.moduleCount(`SELECT count(*) FROM card_confirmed_charges WHERE workflow_key=$1`, in.key)
	if k.moduleCount(`SELECT count(*) FROM card_resolutions WHERE workflow_key=$1`, in.key) != 1 || (closed && (rejections != 1 || confirmed != 0)) || (charged && (rejections != 0 || confirmed != 1)) {
		t.Fatalf("both outcomes were saved: rejections=%d confirmed=%d", rejections, confirmed)
	}
}
