package intake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func pass2AlertServer(t *testing.T) (*Server, *time.Time, *[]string, string) {
	t.Helper()
	s, _ := reviewServer(t)
	now := s.now()
	s.c.Now = func() time.Time { return now }
	titles := []string{}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/settings") {
			writeJSON(w, http.StatusOK, []map[string]string{{"key": "payment_outage_hours", "value": "24"}, {"key": "payment_outage_alert_window_hours", "value": "12"}})
			return
		}
		var body struct {
			Title string `json:"title"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		titles = append(titles, body.Title)
		writeJSON(w, http.StatusCreated, map[string]string{"id": newID()})
	}))
	t.Cleanup(fake.Close)
	s.c.Core = fake.URL
	lead := newID()
	old := now.Add(-durationMinutes((hoursPerDay + one) * sixty))
	if _, err := s.c.DB.Exec(`INSERT INTO leads(id,source,step_reached,created_at,updated_at) VALUES ($1,'public','booking',$2,$2)`, lead, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.c.DB.Exec(`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,result_json,created_at,updated_at) VALUES ($1,$2,'synthetic','synthetic',$3,'{"status":"approved"}',$4,$4)`, "public:"+lead, newID(), hundred, old); err != nil {
		t.Fatal(err)
	}
	return s, &now, &titles, lead
}
func TestReviewPass2AlertIndependence(t *testing.T) {
	s, now, titles, lead := pass2AlertServer(t)
	ctx := context.Background()
	if err := s.watchOutage(ctx); err != nil {
		t.Fatal(err)
	}
	if len(*titles) != one || !strings.Contains((*titles)[zero], "Approved") {
		t.Fatal("expected stuck approval alert")
	}
	for _, at := range []time.Time{now.Add(-durationMinutes((hoursPerDay + one) * sixty)), *now} {
		if _, err := s.c.DB.Exec(`INSERT INTO card_attempts(id,lead_id,attempted_at) VALUES ($1,$2,$3)`, newID(), lead, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.watchOutage(ctx); err != nil {
		t.Fatal(err)
	}
	if len(*titles) != two || (*titles)[one] != "Public intake card payments are not going through" {
		t.Fatalf("stuck approval suppressed outage: %v", *titles)
	}
	if err := s.watchOutage(ctx); err != nil {
		t.Fatal(err)
	}
	if len(*titles) != two {
		t.Fatal("alerts were not deduplicated independently")
	}
}
func TestReviewPass2StoppedAlerts(t *testing.T) {
	for _, state := range []string{"paid", "booked", "resolved"} {
		t.Run(state, func(t *testing.T) {
			s, now, titles, lead := pass2AlertServer(t)
			ctx := context.Background()
			if err := s.watchOutage(ctx); err != nil {
				t.Fatal(err)
			}
			if len(*titles) != one {
				t.Fatal("expected initial stuck alert")
			}
			if state == "resolved" {
				if _, err := s.c.DB.Exec(`INSERT INTO approval_resolutions(lead_id,resolved_by,resolved_at) VALUES ($1,'synthetic-staff',$2)`, lead, *now); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.c.DB.Exec(`UPDATE leads SET paid=$2,step_reached=$3 WHERE id=$1`, lead, state == "paid", state); err != nil {
				t.Fatal(err)
			}
			*now = now.Add(durationMinutes((hoursPerDay + one) * sixty))
			if err := s.watchOutage(ctx); err != nil {
				t.Fatal(err)
			}
			if err := s.notifyApprovedContinuation(ctx, "public:"+lead); err != nil {
				t.Fatal(err)
			}
			if len(*titles) != one {
				t.Fatalf("%s approval kept notifying: %v", state, *titles)
			}
		})
	}
}

func TestReviewPass2PendingIgnoresDeclinedToken(t *testing.T) {
	s, _ := reviewServer(t)
	ctx := context.Background()
	key := newID()
	intent := newID()
	token := newID()
	sum := sha256.Sum256([]byte(token))
	fingerprint := hex.EncodeToString(sum[:])
	receipt := modulekit.ProcessorPaymentResult{IntentID: intent, Status: "pending", AmountCents: modulekit.Cents(hundred), Destination: "operating"}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.c.DB.Exec(`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,result_json,created_at,updated_at) VALUES ($1,$2,'synthetic','synthetic',$3,$4,$5,$5)`, key, intent, hundred, string(raw), s.now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.c.DB.Exec(`INSERT INTO card_declines(intent_id,workflow_key,token_sha256,result_json,attempted_at) VALUES ($1,$2,$3,'{"status":"declined"}',$4)`, newID(), key, fingerprint, s.now()); err != nil {
		t.Fatal(err)
	}
	calls := zero
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if !strings.HasSuffix(r.URL.Path, "/recover") {
			t.Errorf("pending replay tried %s", r.URL.Path)
		}
		writeJSON(w, http.StatusOK, receipt)
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	_, err = s.authorizeCard(ctx, "", key, "synthetic", "synthetic", token, hundred, chargeTerms{})
	var pending *inputError
	if !errors.As(err, &pending) || pending.Code != "payment_pending" || calls != one {
		t.Fatalf("pending receipt replayed old decline: calls=%d err=%v", calls, err)
	}
}

func TestReviewPass2AlertsPerLead(t *testing.T) {
	s, now, titles, lead := pass2AlertServer(t)
	ctx := context.Background()
	other := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO leads(id,source,step_reached,created_at,updated_at) SELECT $1,source,step_reached,created_at,updated_at FROM leads WHERE id=$2`, other, lead); err != nil {
		t.Fatal(err)
	}
	if _, err := s.c.DB.Exec(`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,result_json,created_at,updated_at) SELECT $1,$2,provider_module_id,request_sha256,amount_cents,result_json,created_at,updated_at FROM card_intents WHERE workflow_key=$3`, "public:"+other, newID(), "public:"+lead); err != nil {
		t.Fatal(err)
	}
	for i := zero; i < two; i++ {
		if err := s.watchOutage(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(*titles) != two {
		t.Fatalf("per-lead dedupe: %v", *titles)
	}
	*now = now.Add(durationMinutes((ten + three) * sixty))
	if err := s.watchOutage(ctx); err != nil {
		t.Fatal(err)
	}
	if len(*titles) != four {
		t.Fatalf("unresolved reminders missing: %v", *titles)
	}
}
