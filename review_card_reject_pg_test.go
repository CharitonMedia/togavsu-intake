package intake

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Exercise the HTTP classification with Postgres persistence. Only an authorize
// refusal code is terminal; recover errors and uncertain authorizations stay live.
func TestReviewCardAuthorizeClassification(t *testing.T) {
	s, _ := reviewServer(t)
	for _, tc := range []struct {
		name, code string
		status     int
		terminal   bool
	}{
		{"validation", "validation", 400, true}, {"unlinked", "contract_unlinked", 409, true},
		{"permission", "forbidden", 403, true}, {"scope", "scope_denied", 403, true},
		{"identity", "idempotency_conflict", 409, true}, {"missing", "not_found", 404, true},
		{"request_size", "payload_too_large", 413, true},
		{"provider_no_answer", "conflict", 409, false}, {"provider_response_size", "too_large", 413, false},
		{"unknown_400", "invalid_input", 400, false}, {"unknown_403", "not_allowed", 403, false},
		{"unknown_402", "card_declined", 402, false}, {"unknown_404", "unknown", 404, false},
		{"unknown_409", "unknown", 409, false}, {"unknown_413", "unknown", 413, false},
		{"empty_code", "", 400, false}, {"rate_limit", "rate_limited", 429, false},
		{"server", "unavailable", 503, false}, {"server_allowlisted_code", "validation", 503, false},
		{"pending", "", 202, false}, {"transport", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			key := newID()
			token := newID()
			authorizations, recoveries, notices := 0, 0, 0
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v1/notifications":
					notices++
					writeJSON(w, http.StatusCreated, map[string]string{"id": newID()})
				case strings.HasSuffix(r.URL.Path, "/settings"):
					writeJSON(w, http.StatusOK, []map[string]string{{"key": "payment_outage_alert_window_hours", "value": "12"}, {"key": "payment_outage_hours", "value": "24"}})
				case strings.HasSuffix(r.URL.Path, "/recover"):
					recoveries++
					writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
				default:
					authorizations++
					if tc.status == 0 {
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						conn.Close()
						return
					}
					if tc.status == 202 {
						var in modulekit.ProcessorPaymentWrite
						if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
							t.Error(err)
						}
						writeJSON(w, http.StatusAccepted, modulekit.ProcessorPaymentResult{IntentID: in.IntentID, Status: "pending", AmountCents: in.AmountCents, Destination: in.Destination})
						return
					}
					writeJSON(w, tc.status, map[string]string{"code": tc.code, "detail": "Synthetic refusal detail"})
				}
			}))
			defer fake.Close()
			s.c.Core = fake.URL
			_, err := s.authorizeCard(ctx, "", key, "synthetic", "synthetic", token, hundred, chargeTerms{})
			terminal := tc.terminal
			var failure *inputError
			if terminal && (!errors.As(err, &failure) || failure.Code != "card_rejected") {
				t.Fatalf("rejection: %v", err)
			}
			if !terminal && err == nil {
				t.Fatal("uncertain authorization succeeded")
			}
			var count int
			if err := s.c.DB.QueryRow(`SELECT count(*) FROM card_rejections WHERE workflow_key=$1`, key).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if (count == 1) != terminal {
				t.Fatal("wrong terminal classification")
			}
			_, err = s.authorizeCard(ctx, "", key, "synthetic", "synthetic", token, hundred, chargeTerms{})
			if terminal {
				var intent string
				if err := s.c.DB.QueryRow(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key).Scan(&intent); err != nil {
					t.Fatal(err)
				}
				if _, err := s.c.DB.Exec(`UPDATE card_intents SET created_at=$2 WHERE workflow_key=$1`, key, s.now().Add(-durationMinutes((hoursPerDay+one)*sixty))); err != nil {
					t.Fatal(err)
				}
				if _, err := s.c.DB.Exec(`UPDATE outage_alerts SET claimed_at=$2 WHERE id=$1`, "continuation:rejected:"+intent, s.now().Add(-durationMinutes((hoursPerDay+one)*sixty))); err != nil {
					t.Fatal(err)
				}
				if err := s.watchOutage(ctx); err != nil {
					t.Fatal(err)
				}
				if !errors.As(err, &failure) || failure.Code != "card_rejected" || authorizations != 1 || recoveries != 0 || notices != 1 {
					t.Fatalf("rejection replay: %v auth=%d recover=%d notices=%d", err, authorizations, recoveries, notices)
				}
				_, err = s.authorizeCard(ctx, "", key, "synthetic", "synthetic", newID(), hundred, chargeTerms{})
				if !errors.As(err, &failure) || failure.Code != "card_rejected" || authorizations != 2 || notices != 2 {
					t.Fatalf("fresh rejected attempt: %v", err)
				}
				var rotated string
				if err := s.c.DB.QueryRow(`SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key).Scan(&rotated); err != nil {
					t.Fatal(err)
				}
				if rotated == intent {
					t.Fatal("fresh token reused rejected intent")
				}
				_, err = s.authorizeCard(ctx, "", key, "synthetic", "synthetic", token, hundred, chargeTerms{})
				if !errors.As(err, &failure) || failure.Code != "card_rejected" || authorizations != 2 || recoveries != 0 {
					t.Fatal("historical rejected token was reused")
				}
			} else {
				if !errors.As(err, &failure) || failure.Code != "payment_pending" || authorizations != 1 || recoveries != 1 {
					t.Fatalf("uncertain intent was reauthorized: %v auth=%d recover=%d", err, authorizations, recoveries)
				}
				_, err = s.authorizeCard(ctx, "", key, "synthetic", "synthetic", newID(), hundred, chargeTerms{})
				if !errors.As(err, &failure) || failure.Code != "payment_pending" || authorizations != 1 || recoveries != 2 {
					t.Fatalf("fresh card reauthorized uncertain intent: %v", err)
				}
			}
		})
	}
}

func TestReviewCardFix1RejectionWatchHistory(t *testing.T) {
	for _, state := range []string{"staff", "active", "paid", "resolved", "booked"} {
		t.Run(state, func(t *testing.T) {
			s, c := reviewServer(t)
			ctx := context.Background()
			lead, key := newID(), newID()
			if state != "staff" {
				key = "public:" + lead
				if _, err := s.c.DB.Exec(`INSERT INTO leads(id,source,step_reached,paid,created_at,updated_at) VALUES ($1,'public','booking',$2,$3,$3)`, lead, state == "paid", s.now()); err != nil {
					t.Fatal(err)
				}
				if state == "resolved" {
					if _, err := s.c.DB.Exec(`INSERT INTO approval_resolutions(lead_id,resolved_by,resolved_at) VALUES ($1,$2,$3)`, lead, c.Staff.ID, s.now()); err != nil {
						t.Fatal(err)
					}
				}
				if state == "booked" {
					if _, err := s.c.DB.Exec(`UPDATE leads SET step_reached='booked' WHERE id=$1`, lead); err != nil {
						t.Fatal(err)
					}
				}
			}
			original, second := newID(), newID()
			if _, err := s.c.DB.Exec(`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,created_at,updated_at) VALUES ($1,$2,'synthetic','synthetic',100,$3,$3)`, key, original, s.now()); err != nil {
				t.Fatal(err)
			}
			for _, intent := range []string{original, second} {
				if _, err := s.c.DB.Exec(`INSERT INTO card_rejections(intent_id,workflow_key,token_sha256,http_status,code,attempted_at) VALUES ($1,$2,$3,403,'scope_denied',$4)`, intent, key, newID(), s.now()); err != nil {
					t.Fatal(err)
				}
			}
			notices := 0
			fail := true
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/notifications" {
					t.Errorf("unexpected request: %s", r.URL.Path)
				}
				if fail {
					writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "unavailable"})
					return
				}
				notices++
				writeJSON(w, http.StatusCreated, map[string]string{"id": newID()})
			}))
			defer fake.Close()
			s.c.Core = fake.URL
			active := state == "staff" || state == "active"
			if active {
				if err := s.alertCardRejection(ctx, key, original); err == nil {
					t.Fatal("notification failure was ignored")
				}
				var claims int
				if err := s.c.DB.QueryRow(`SELECT count(*) FROM outage_alerts`).Scan(&claims); err != nil || claims != 0 {
					t.Fatalf("failed notice retained claim: %d %v", claims, err)
				}
			}
			// Both rejections are historical now, and neither notice was delivered.
			if _, err := s.c.DB.Exec(`UPDATE card_intents SET intent_id=$2 WHERE workflow_key=$1`, key, newID()); err != nil {
				t.Fatal(err)
			}
			if active {
				if err := s.watchCardRejections(ctx); err == nil {
					t.Fatal("historical notification failures were not retried")
				}
			}
			fail = false
			for i := 0; i < 2; i++ {
				if err := s.watchCardRejections(ctx); err != nil {
					t.Fatal(err)
				}
			}
			want := 0
			if active {
				want = 2
			}
			var claims, waiting int
			if err := s.c.DB.QueryRow(`SELECT count(*) FROM outage_alerts WHERE id IN ($1,$2)`, "continuation:rejected:"+original, "continuation:rejected:"+second).Scan(&claims); err != nil {
				t.Fatal(err)
			}
			if err := s.c.DB.QueryRow(`SELECT count(*) FROM card_rejections r WHERE NOT EXISTS(SELECT 1 FROM outage_alerts a WHERE a.id='continuation:rejected:' || r.intent_id)`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if notices != want || claims != 2 || waiting != 0 {
				t.Fatalf("notices=%d want=%d claims=%d waiting=%d", notices, want, claims, waiting)
			}
			if !active {
				// A later state change must not resurrect permanently suppressed notices.
				if _, err := s.c.DB.Exec(`UPDATE leads SET paid=false,step_reached='booking' WHERE id=$1`, lead); err != nil {
					t.Fatal(err)
				}
				if _, err := s.c.DB.Exec(`DELETE FROM approval_resolutions WHERE lead_id=$1`, lead); err != nil {
					t.Fatal(err)
				}
				if err := s.watchCardRejections(ctx); err != nil {
					t.Fatal(err)
				}
				if notices != 0 {
					t.Fatal("suppressed notices were reconsidered")
				}
			}
		})
	}
}
