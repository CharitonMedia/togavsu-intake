package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestReviewFixBindBeforeClaim(t *testing.T) {
	s, c := reviewServer(t)
	c.Admin.Must(http.StatusOK, "PUT", "/api/v1/modules/intake/settings", map[string]string{"public_flow_enabled": "true"})
	ctx := context.Background()
	token, err := s.issueStep("")
	if err != nil {
		t.Fatal(err)
	}
	csrf, err := s.csrfFor(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.readStep(httptest.NewRequest("GET", "/?step_token="+token, nil))
	if err != nil {
		t.Fatal(err)
	}
	a, b := newID(), newID()
	for id, nonce := range map[string]string{a: st.Nonce, b: newID()} {
		if _, err := s.c.DB.Exec(`INSERT INTO leads(id,nonce,source,step_reached,created_at,updated_at) VALUES ($1,$2,'public','booking',$3,$3)`, id, nonce, s.now()); err != nil {
			t.Fatal(err)
		}
	}
	key := "public:" + b
	if err := s.claimCall(ctx, key); err != nil {
		t.Fatal(err)
	}
	defer s.releaseCall(ctx, key)
	for _, path := range []string{"/api/public/book", "/api/public/pay"} {
		raw, _ := json.Marshal(map[string]string{"lead_id": b, "step_token": token, "csrf": csrf})
		req := httptest.NewRequest("POST", path, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s token for A reached B's claim: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}
func TestReviewFixPhonePublicNamespace(t *testing.T) {
	s, _ := reviewServer(t)
	ctx := context.Background()
	key := "public:" + newID()
	if err := s.claimCall(ctx, key); err != nil {
		t.Fatal(err)
	}
	defer s.releaseCall(ctx, key)
	_, err := s.takeCall(ctx, viewer{}, phoneRequest{IdempotencyKey: key})
	refusal, ok := err.(*inputError)
	if !ok || refusal.Status != http.StatusUnprocessableEntity || !strings.Contains(refusal.Msg, "reserved") {
		t.Fatalf("phone key collided with public claim: %v", err)
	}
}

func TestReviewFixApprovedOutageWatch(t *testing.T) {
	s, _ := reviewServer(t)
	now := s.now()
	lead := newID()
	old := now.Add(-durationMinutes((hoursPerDay + one) * sixty))
	if _, err := s.c.DB.Exec(`INSERT INTO leads(id,source,step_reached,created_at,updated_at) VALUES ($1,'public','booking',$2,$2)`, lead, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.c.DB.Exec(`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,result_json,created_at,updated_at) VALUES ($1,$2,'synthetic','synthetic',$3,$4,$5,$5)`, "public:"+lead, newID(), hundred, `{"status":"approved"}`, old); err != nil {
		t.Fatal(err)
	}
	// A legacy successful authorization must not silence an unfinished approval,
	// nor should another client's recent completed payment silence it.
	if _, err := s.c.DB.Exec(`INSERT INTO card_attempts(id,lead_id,attempted_at,succeeded_at) VALUES ($1,$2,$3,$4)`, newID(), lead, old, now); err != nil {
		t.Fatal(err)
	}
	notices := zero
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/settings") {
			writeJSON(w, http.StatusOK, []map[string]string{{"key": "payment_outage_hours", "value": "24"}, {"key": "payment_outage_alert_window_hours", "value": "12"}})
			return
		}
		notices++
		writeJSON(w, http.StatusCreated, map[string]any{"id": newID()})
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	if err := s.watchOutage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if notices != one {
		t.Fatalf("approved continuation hidden from outage watch: %d notifications", notices)
	}
}

func TestReviewFixBusyMatchesAllDayMarker(t *testing.T) {
	s, _ := reviewServer(t)
	ctx := context.Background()
	offered, err := s.offerSlots(ctx, "", false, "", "")
	if err != nil || len(offered) == zero {
		t.Fatalf("slots: %v", err)
	}
	pick := offered[zero]
	start, _ := time.Parse(time.RFC3339, pick.Start)
	marker := coreEvent{Title: "Synthetic all-day marker", StartsAt: pick.Start, EndsAt: start.Add(durationMinutes(pick.Duration)).Format(time.RFC3339), AllDay: true}
	target, err := url.Parse(s.c.Core)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	busy := false
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/calendar-events" {
			proxy.ServeHTTP(w, r)
			return
		}
		rows := []coreEvent{}
		switch r.URL.Query().Get("view") {
		case "":
			rows = append(rows, marker)
		case "occupancy":
			interval := coreEvent{StartsAt: marker.StartsAt, EndsAt: marker.EndsAt, AllDay: true}
			rows = append(rows, interval)
			if busy {
				// Core 2i distinguishes the marker from a separate timed event
				// with identical bounds. Keep the original blocking assertion.
				timed := interval
				timed.AllDay = false
				rows = append(rows, timed)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": rows})
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	check := func(want bool) {
		t.Helper()
		slots, err := s.offerSlots(ctx, "", false, "", "")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, sl := range slots {
			if sl.Start == pick.Start {
				found = true
			}
		}
		if found != want {
			t.Fatalf("all-day marker and real busy=%v: slot offered=%v", busy, found)
		}
	}
	check(true)
	busy = true
	check(false)
}
