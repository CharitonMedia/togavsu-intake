package acceptance

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestFixPass1InPersonRecheckAllActiveUsers(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	pick := k.slots(false)[0]
	// An event assigned to a non-default active attendee blocks the slot for
	// every format but video, and public answers show none of its details.
	k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"matter_id": k.Open, "title": "Private assigned sample", "kind": "block",
		"starts_at": pick.Start, "ends_at": mustTime(pick.Start).Add(time.Hour).Format(time.RFC3339),
		"attendee_user_ids": []string{k.Staff.ID},
	})
	before := k.matters()
	for i, id := range []string{"", k.Attorney.ID, "unknown-synthetic-user"} {
		body := k.phoneBody(phoneIn{date: pick.Date, clock: pick.Time, email: k.email("all-active"), phone: k.phone(), method: "pro_bono", key: "all-active-" + string(rune('a'+i))})
		body["format"], body["attorney_user_id"] = "in_person", id
		r := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
		if k.code(r) != "slot_unavailable" || k.matters() != before {
			t.Fatalf("staff recheck: %s", r.Body)
		}
	}
	p := k.public("SyntheticAllActive/2026")
	p.start()
	k.want(p.lead(k.email("all-active-public"), k.phone(), "Avery", "Sample"), http.StatusCreated)
	for _, id := range []string{"", k.Attorney.ID, "unknown-synthetic-user"} {
		r := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "date": pick.Date, "time": pick.Time, "format": "in_person", "attorney_user_id": id}), http.StatusConflict)
		if k.code(r) != "slot_unavailable" || strings.Contains(r.Body, k.Open) || strings.Contains(r.Body, "Private assigned") {
			t.Fatalf("public recheck: %s", r.Body)
		}
	}
	for _, id := range []string{k.Staff.ID, "unknown-synthetic-user"} {
		k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "date": pick.Date, "time": pick.Time, "format": "video", "attorney_user_id": id}), http.StatusUnprocessableEntity)
	}
	// A video booking with its validated attorney at a free time is accepted.
	var late slot
	for _, sl := range k.slots(false) {
		if !mustTime(sl.Start).Before(mustTime(pick.Start).Add(time.Hour)) {
			late = sl
			break
		}
	}
	if late.Start == "" {
		t.Fatal("no free later slot")
	}
	r := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "date": late.Date, "time": late.Time, "format": "video", "attorney_user_id": k.Attorney.ID}), http.StatusOK)
	p.tok = k.str(r, "step_token")
	// The selected attorney becoming busy must also block the payment recheck.
	k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"matter_id": k.Open, "title": "Private attorney sample", "kind": "block", "starts_at": late.Start, "ends_at": mustTime(late.Start).Add(time.Hour).Format(time.RFC3339), "attendee_user_ids": []string{k.Attorney.ID},
	})
	r = k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "amount_cents": feeCents}), http.StatusConflict)
	if k.code(r) != "slot_unavailable" || k.matters() != before {
		t.Fatalf("video recheck: %s", r.Body)
	}
	body := k.phoneBody(phoneIn{date: late.Date, clock: late.Time, email: k.email("busy-video"), phone: k.phone(), method: "pro_bono", key: "busy-video"})
	body["format"], body["attorney_user_id"] = "video", k.Attorney.ID
	r = k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusConflict)
	if k.code(r) != "slot_unavailable" {
		t.Fatalf("staff video recheck: %s", r.Body)
	}
}

func TestFixPass1PublicPaymentRechecksAllActiveUsers(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	pick := k.slots(false)[0]
	p := k.public("SyntheticPaymentBusy/2026")
	p.start()
	k.want(p.lead(k.email("payment-busy"), k.phone(), "Avery", "Sample"), http.StatusCreated)
	book := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "date": pick.Date, "time": pick.Time, "format": "in_person", "attorney_user_id": k.Attorney.ID}), http.StatusOK)
	p.tok = k.str(book, "step_token")
	k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"matter_id": k.Open, "title": "Private late sample", "kind": "block", "starts_at": pick.Start, "ends_at": mustTime(pick.Start).Add(time.Hour).Format(time.RFC3339), "attendee_user_ids": []string{k.Staff.ID},
	})
	before := k.matters()
	r := k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "amount_cents": feeCents}), http.StatusConflict)
	if k.code(r) != "slot_unavailable" || k.matters() != before {
		t.Fatalf("public payment recheck: %s", r.Body)
	}
	r = k.want(p.do("GET", "/p/intake/api/public/slots?step_token="+url.QueryEscape(p.tok)+"&format=in_person&attorney_user_id="+k.Attorney.ID, nil), http.StatusOK)
	if strings.Contains(r.Body, pick.Start) {
		t.Fatal("non-video slot listing narrowed to supplied attorney")
	}
}
