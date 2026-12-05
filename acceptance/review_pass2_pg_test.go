package acceptance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The same old declined token must recover the current approval. Keep the
// continuation unavailable for one replay to observe its reservation and history.
func TestReviewPass2DeclinedReplayAfterApproval(t *testing.T) {
	for _, channel := range []string{"public", "phone"} {
		t.Run(channel, func(t *testing.T) {
			k, p, lead, _, ctl, transport := reviewFixCard(t)
			a, b := fakeCardToken(t), fakeCardToken(t)
			key, owner := "public:"+lead, lead
			var phone phoneIn
			pay := func(token string) coretest.Resp {
				return p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token))
			}
			if channel == "phone" {
				// A failed decline-record contact write leaves a durable declined receipt,
				// with no terminal intake_call yet. B can then authorize on the same key.
				transport.failContact.Store(true)
				phone = phoneIn{key: "synthetic-pass2-replay", email: k.email("pass2"), phone: k.phone(), method: "card"}
				phone.date, phone.clock = k.bookable(false)
				key, owner = phone.key, phone.key
				pay = func(token string) coretest.Resp { phone.token = token; return k.postPhoneDuring(coretest.Staff, phone) }
			}
			ctl.processor.DeclineNext("card_declined")
			decline := pay(a)
			if channel == "public" {
				k.want(decline, http.StatusPaymentRequired)
			} else {
				k.want(decline, http.StatusBadGateway)
			}
			transport.failContact.Store(true)
			k.want(pay(b), http.StatusConflict)
			if !strings.Contains(k.moduleString(`SELECT result_json FROM card_intents WHERE workflow_key=$1`, key), `"approved"`) {
				t.Fatal("B did not leave a stored approval")
			}
			calls, recoveries := len(ctl.processor.Calls()), transport.recoveries.Load()
			declines := k.moduleCount(`SELECT count(*) FROM card_declines WHERE workflow_key=$1`, key)
			callsDeclined := k.moduleCount(`SELECT count(*) FROM intake_calls WHERE idempotency_key=$1 AND payment_decline_json<>''`, key)
			replay := k.want(pay(a), http.StatusConflict)
			if k.code(replay) != "payment_continuation_pending" || transport.recoveries.Load() != recoveries+1 {
				t.Fatalf("old decline bypassed approval recovery: %s", replay.Body)
			}
			if len(ctl.processor.Calls()) != calls || ctl.processor.Charges() != 1 {
				t.Fatal("approval replay reached provider")
			}
			if k.moduleCount(`SELECT count(*) FROM card_declines WHERE workflow_key=$1`, key) != declines || k.moduleCount(`SELECT count(*) FROM intake_calls WHERE idempotency_key=$1 AND payment_decline_json<>''`, key) != callsDeclined {
				t.Fatal("approval replay recorded a decline")
			}
			if k.moduleCount(`SELECT count(*) FROM slot_holds WHERE owner=$1`, owner) != 1 {
				t.Fatal("approval replay released the slot")
			}
			transport.failContact.Store(false)
			paid := k.want(pay(a), http.StatusCreated)
			if k.cardPayments(k.str(paid, "matter_id")) != 1 || ctl.processor.Charges() != 1 || len(ctl.processor.Calls()) != calls {
				t.Fatal("old token did not finish the existing approval")
			}
		})
	}
}

// Freeze the exact pre-change JSON field order, including every zero field:
// phoneRequest had no omitempty, and the original public digest included its slot.
func legacyPublicDigest(t *testing.T, k *kit, lead string) string {
	t.Helper()
	var p struct {
		First, Last, Email, Phone, Situation, Date, Time, Format string
		Emergency                                                bool
		Others                                                   []string
	}
	if err := json.Unmarshal([]byte(k.moduleString(`SELECT payload_json FROM leads WHERE id=$1`, lead)), &p); err != nil {
		t.Fatal(err)
	}
	others, err := json.Marshal(p.Others)
	if err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"IdempotencyKey":%q,"First":%q,"Last":%q,"Email":%q,"Phone":%q,"PracticeAreaID":%q,"Referral":"","Situation":%q,"Emergency":%t,"Notes":"","ContactID":"","Force":false,"AttachMatterID":"","Format":%q,"Date":%q,"Time":%q,"Method":"card","AmountCents":%d,"AmountSet":false,"PaymentToken":"","StartsAt":"","AttorneyUserID":"","Others":%s}`, "public:"+lead, p.First, p.Last, p.Email, p.Phone, k.PracticeArea, p.Situation, p.Emergency, p.Format, p.Date, p.Time, feeCents, others)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
func TestReviewPass2LegacyPublicDigest(t *testing.T) {
	k, p, lead, _, ctl, transport := reviewFixCard(t)
	transport.failContact.Store(true)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
	if _, err := k.ModuleDB("intake").Exec(`UPDATE card_intents SET request_sha256=$2 WHERE workflow_key=$1`, "public:"+lead, legacyPublicDigest(t, k, lead)); err != nil {
		t.Fatal(err)
	}
	calls := len(ctl.processor.Calls())
	transport.failContact.Store(false)
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
	if paid.JSON["paid"] != true || k.cardPayments(k.str(paid, "matter_id")) != 1 || len(ctl.processor.Calls()) != calls || ctl.processor.Charges() != 1 {
		t.Fatal("legacy approval did not recover and complete")
	}
}

func failPass2Table(t *testing.T, k *kit, table, operation string) func() {
	t.Helper()
	db := k.ModuleDB("intake")
	// Table and operation are test-owned identifiers, never request input.
	if _, err := db.Exec(`CREATE FUNCTION synthetic_pass2_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic continuation failure'; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER synthetic_pass2_failure BEFORE ` + operation + ` ON ` + table + ` FOR EACH ROW EXECUTE FUNCTION synthetic_pass2_failure()`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := db.Exec(`DROP TRIGGER synthetic_pass2_failure ON ` + table + `; DROP FUNCTION synthetic_pass2_failure()`); err != nil {
			t.Fatal(err)
		}
	}
}
func TestReviewPass2RebookCreatedEvent(t *testing.T) {
	for _, choice := range []string{"same slot", "new slot"} {
		t.Run(choice, func(t *testing.T) {
			k, p, lead, start, ctl, _ := reviewFixCard(t)
			before := k.events()
			restore := failPass2Table(t, k, "bookings", "INSERT")
			k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
			if k.events() != before+1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 0 {
				t.Fatal("fault did not follow event creation")
			}
			matter := k.moduleString(`SELECT matter_id FROM leads WHERE id=$1`, lead)
			event := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events?matter_id="+matter, nil)
			var rows struct {
				Data []struct {
					ID string `json:"id"`
				}
			}
			k.decode(event, &rows)
			if len(rows.Data) != 1 {
				t.Fatal("expected one consult event")
			}
			eventID := rows.Data[0].ID
			restore()
			replacement := start
			if choice == "new slot" {
				replacement = k.publicBook(p, lead)
				if replacement == start {
					t.Fatal("rebooking did not select a new slot")
				}
			}
			paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
			if paid.JSON["paid"] != true || ctl.processor.Charges() != 1 || k.events() != before+1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1 AND starts_at=$2 AND calendar_event_id=$3`, lead, mustTime(replacement), eventID) != 1 {
				t.Fatal("rebooking lost or duplicated its created event")
			}
			ev := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+eventID, nil)
			if !mustTime(k.str(ev, "starts_at")).Equal(mustTime(replacement)) {
				t.Fatal("calendar event stayed at old time")
			}
		})
	}
}
func TestReviewPass2CompletedCleanupFailure(t *testing.T) {
	k, p, lead, _, ctl, _ := reviewFixCard(t)
	restore := failPass2Table(t, k, "slot_holds", "DELETE")
	defer restore()
	before := k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE '%incomplete%'`)
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusCreated)
	if paid.JSON["paid"] != true || ctl.processor.Charges() != 1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 || k.moduleString(`SELECT step_reached FROM leads WHERE id=$1`, lead) != "paid" {
		t.Fatal("completed booking was reported incomplete")
	}
	if k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE '%incomplete%'`) != before {
		t.Fatal("completed booking sent incomplete notice")
	}
	if !strings.Contains(k.logs.String(), "slot release failed") {
		t.Fatal("cleanup failure was not logged")
	}
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusOK)
}

func TestReviewPass2ResolveApproval(t *testing.T) {
	k, p, lead, _, _, transport := reviewFixCard(t)
	transport.failContact.Store(true)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
	path := "/api/leads/" + lead + "/resolve"
	home := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
	if !strings.Contains(home.Body, path) {
		t.Error("Leads list has no resolve action")
	}
	api := k.want(k.do(coretest.Staff, "GET", "/api/openapi.json", "", nil), http.StatusOK)
	if !strings.Contains(api.Body, "/api/leads/{id}/resolve") {
		t.Error("resolve action missing from OpenAPI")
	}
	k.want(k.do(coretest.ClientRole, "POST", path, "", nil), http.StatusForbidden)
	// Submit the actual staff form with only its rendered context and CSRF.
	form := url.Values{"context": {html.UnescapeString(hiddenValue(home.Body, "context"))}, "csrf": {html.UnescapeString(hiddenValue(home.Body, "csrf"))}}
	if form.Get("csrf") == "" {
		t.Fatal("resolve form omitted frame CSRF")
	}
	req, err := http.NewRequest(http.MethodPost, k.URL+"/m/intake"+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := k.Staff.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("rendered resolve form: %d %s", response.StatusCode, raw)
	}
	k.want(k.do(coretest.Staff, "POST", path, "", nil), http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM approval_resolutions WHERE lead_id=$1 AND resolved_by=$2`, lead, k.Staff.ID) != 1 {
		t.Fatal("resolution was not durably attributed")
	}
	home = k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
	if strings.Contains(home.Body, path) {
		t.Fatal("resolved attempt still offers resolution")
	}
	// A retry still fails, but resolution prevents the immediate notice from returning.
	before := k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE '%incomplete%'`)
	if _, err := k.ModuleDB("intake").Exec(`DELETE FROM outage_alerts`); err != nil {
		t.Fatal(err)
	}
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusConflict)
	if k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE '%incomplete%'`) != before {
		t.Fatal("resolved approval sent another immediate notice")
	}
}

func TestReviewPass2RebookBackToEarlierSlot(t *testing.T) {
	k, p, lead, original, ctl, _ := reviewFixCard(t)
	restore := failPass2Table(t, k, "bookings", "INSERT")
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
	// Repeated booking insert failures let the same event move A -> B -> A -> B.
	// Returning to B must use a fresh update key, even though that slot was used.
	next := k.publicBook(p, lead)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusConflict)
	for _, at := range []string{original, next} {
		r := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "starts_at": at, "format": "in_person"}), http.StatusOK)
		p.tok = k.str(r, "step_token")
		k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusConflict)
	}
	restore()
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
	event := k.moduleString(`SELECT calendar_event_id FROM bookings WHERE lead_id=$1`, lead)
	ev := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil)
	if !mustTime(k.str(ev, "starts_at")).Equal(mustTime(next)) || ctl.processor.Charges() != 1 || k.Count(`SELECT count(*) FROM core.calendar_events WHERE matter_id=$1`, k.str(paid, "matter_id")) != 1 {
		t.Fatal("returning to a previous slot replayed an obsolete event move")
	}
}

func TestReviewPass2LostEventResponse(t *testing.T) {
	for _, choice := range []string{"same slot", "new slot"} {
		t.Run(choice, func(t *testing.T) {
			k, p, lead, start, ctl, transport := reviewFixCard(t)
			before := k.events()
			transport.loseEvent.Store(true)
			k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
			if k.events() != before+1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 0 {
				t.Fatal("event create response loss did not leave an unbooked event")
			}
			if choice == "new slot" {
				start = k.publicBook(p, lead)
			}
			paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
			if paid.JSON["paid"] != true || k.events() != before+1 || ctl.processor.Charges() != 1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1 AND starts_at=$2`, lead, mustTime(start)) != 1 {
				t.Fatal("lost event response blocked or duplicated recovery")
			}
		})
	}
}
