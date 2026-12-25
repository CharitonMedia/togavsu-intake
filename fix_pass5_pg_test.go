package intake

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestFixPass5CallerConflicts(t *testing.T) {
	s, c := reviewServer(t)
	tok := c.ContextFor(coretest.Staff, ID, "")
	v := viewer{Token: tok, UserID: c.Staff.ID, Roles: []string{"staff"}}
	in := phoneRequest{IdempotencyKey: newID(), First: "Avery", Last: "Sample", Email: "avery@example.test", Phone: "+15555550123", PracticeAreaID: c.PracticeArea, Method: "pro_bono", Notes: "Original call note"}
	transport := &pass4LostWrite{path: "/api/v1/events"}
	transport.lose.Store(true)
	s.c.HTTP = &http.Client{Transport: transport}
	if _, err := s.takeCall(context.Background(), v, in); err == nil || transport.lose.Load() {
		t.Fatalf("missing failed continuation: %v", err)
	}
	beforeMatters := c.Count(`SELECT count(*) FROM core.matters`)
	beforeNotes := c.Count(`SELECT count(*) FROM core.notes`)
	// Changed details conflict, whoever sends them. Another person with the original
	// details takes the intake over instead (1.0.3); that is checked after this loop.
	for _, field := range []string{"email", "notes", "staff"} {
		t.Run(field, func(t *testing.T) {
			changed, who := in, v
			switch field {
			case "email":
				changed.Email = "corrected@example.test"
			case "notes":
				changed.Notes = "Corrected call note"
			case "staff":
				who.UserID = c.Attorney.ID
				who.Token = c.ContextFor(coretest.Attorney, ID, "")
				changed.Notes = "Corrected call note"
			}
			restarted := New(s.c)
			if _, err := restarted.takeCall(context.Background(), who, changed); !isInputCode(err, "idempotency_conflict") {
				t.Fatalf("changed %s: %v", field, err)
			}
			if c.Count(`SELECT count(*) FROM core.matters`) != beforeMatters || c.Count(`SELECT count(*) FROM core.notes`) != beforeNotes {
				t.Fatal("conflict wrote records")
			}
			if c.Count(`SELECT count(*) FROM mod_intake.intake_calls WHERE idempotency_key=$1`, in.IdempotencyKey) != 0 {
				t.Fatal("conflict saved new local caller values")
			}
		})
	}
	// Another person with the original details takes the unfinished intake over. It is
	// audited, and the records already made are returned, not made again.
	other := viewer{Token: c.ContextFor(coretest.Attorney, ID, ""), UserID: c.Attorney.ID, Roles: []string{"attorney"}}
	taken, err := New(s.c).takeCall(context.Background(), other, in)
	if err != nil {
		t.Fatalf("takeover with the original details: %v", err)
	}
	if c.Count(`SELECT count(*) FROM core.matters`) != beforeMatters || c.Count(`SELECT count(*) FROM core.notes`) != beforeNotes {
		t.Fatal("the takeover made a second matter or note")
	}
	if c.Count(`SELECT count(*) FROM mod_intake.workflow_adoptions WHERE workflow_key=$1 AND from_principal=$2 AND to_principal=$3`, in.IdempotencyKey, "user:"+c.Staff.ID, "user:"+c.Attorney.ID) != 1 ||
		c.Count(`SELECT count(*) FROM mod_intake.intake_calls WHERE idempotency_key=$1`, in.IdempotencyKey) != 1 {
		t.Fatal("the takeover was not audited or did not save the call")
	}
	out, err := s.takeCall(context.Background(), v, in)
	if err != nil {
		t.Fatal(err)
	}
	if out["id"] != taken["id"] {
		t.Fatalf("a replay of the finished intake saved another call: %v %v", out["id"], taken["id"])
	}
	// Completed replay must still check caller input and identity.
	in.Email = "corrected@example.test"
	if _, err := s.takeCall(context.Background(), v, in); !isInputCode(err, "idempotency_conflict") {
		t.Fatalf("completed replay: %v", err)
	}
	var notes, email string
	if err := s.c.DB.QueryRow(`SELECT call_notes,portal_email FROM intake_calls WHERE id=$1`, out["id"]).Scan(&notes, &email); err != nil {
		t.Fatal(err)
	}
	if notes != "Original call note" || email != "avery@example.test" {
		t.Fatalf("local record drifted: %s %s", notes, email)
	}
}

func TestFixPass5PrincipalSnapshots(t *testing.T) {
	s, _ := reviewServer(t)
	ctx := context.Background()
	first, rotated, second := newID(), newID(), newID()
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/context-tokens/verify") {
			user := "first"
			if r.Header.Get(contextHeader) == second {
				user = "second"
			}
			writeJSON(w, http.StatusOK, map[string]string{"viewer_user_id": user})
			return
		}
		calls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.Header.Get(contextHeader) == second && body["email"] != "second@example.test" {
			t.Errorf("cross-user body replay: %v", body)
		}
		if r.Header.Get(contextHeader) != second && body["email"] != "first@example.test" {
			t.Errorf("changed original caller: %v", body)
		}
		expected := "2026-11-25"
		if r.Header.Get(contextHeader) == second {
			expected = "2026-11-28"
		}
		if body["opened_on"] != expected {
			t.Errorf("derived date drifted: %v want %s", body, expected)
		}
		writeJSON(w, http.StatusCreated, map[string]string{"id": newID()})
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	key := newID()
	body := map[string]any{"email": "first@example.test", "opened_on": "2026-11-25"}
	if err := s.callIdem(ctx, http.MethodPost, "/api/v1/matters", first, key, body, nil); err != nil {
		t.Fatal(err)
	}
	body["opened_on"] = "2026-11-28"
	if err := New(s.c).callIdem(ctx, http.MethodPost, "/api/v1/matters", rotated, key, body, nil); err != nil {
		t.Fatal(err)
	}
	body["email"] = "second@example.test"
	if err := s.callIdem(ctx, http.MethodPost, "/api/v1/matters", second, key, body, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.callIdem(ctx, http.MethodPost, "/api/v1/matters", first, key, body, nil); !isInputCode(err, "idempotency_conflict") {
		t.Fatalf("same user changed input: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls=%d", calls.Load())
	}
	var n int
	if err := s.c.DB.QueryRow(`SELECT count(*) FROM retry_requests WHERE idempotency_key=$1 AND derived_json NOT LIKE '%email%'`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("principal snapshots=%d", n)
	}
}

func TestFixPass5ConcurrentCallerConflict(t *testing.T) {
	s, _ := reviewServer(t)
	var writes atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		io.Copy(io.Discard, r.Body)
		writeJSON(w, http.StatusCreated, map[string]string{"id": "synthetic"})
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	key := newID()
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, email := range []string{"avery@example.test", "corrected@example.test"} {
		wg.Add(1)
		go func(email string) {
			defer wg.Done()
			<-start
			results <- s.callIdem(context.Background(), http.MethodPost, "/api/v1/client-access", "", key, map[string]any{"email": email}, nil)
		}(email)
	}
	close(start)
	wg.Wait()
	close(results)
	conflicts := 0
	for err := range results {
		if isInputCode(err, "idempotency_conflict") {
			conflicts++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if conflicts != 1 || writes.Load() != 1 {
		t.Fatalf("conflicts=%d writes=%d", conflicts, writes.Load())
	}
}

func TestFixPass5HistoricalOpeningBackfill(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	old := time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC)
	now := old.AddDate(0, 0, 4)
	s.c.Now = func() time.Time { return now }
	for _, scenario := range []string{"lead only", "earlier card", "old saved terms", "new decline"} {
		t.Run(scenario, func(t *testing.T) {
			id := newID()
			key := "public:" + id
			if _, err := s.c.DB.Exec(`INSERT INTO leads(id,source,step_reached,created_at,updated_at) VALUES ($1,'public','processing',$2,$2)`, id, old); err != nil {
				t.Fatal(err)
			}
			want := "2026-11-22" // 02:00 UTC is the previous Chicago date.
			if scenario == "earlier card" {
				if _, err := s.c.DB.Exec(`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,created_at,updated_at) VALUES ($1,$2,'synthetic','synthetic',15000,$3,$3)`, key, newID(), old.AddDate(0, 0, -1)); err != nil {
					t.Fatal(err)
				}
				want = "2026-11-21"
			}
			if scenario == "old saved terms" {
				if _, err := s.c.DB.Exec(`INSERT INTO continuation_terms VALUES ($1,'2026-11-20','unpaid','',15000)`, key); err != nil {
					t.Fatal(err)
				}
				want = "2026-11-20"
			}
			if scenario == "new decline" {
				if _, err := s.c.DB.Exec(`INSERT INTO continuation_births VALUES ($1)`, key); err != nil {
					t.Fatal(err)
				}
				want = now.In(chicagoLocation(t)).Format(time.DateOnly)
			}
			if err := s.prepareContinuation(ctx, "", key); err != nil {
				t.Fatal(err)
			}
			date, err := s.openingDate(ctx, "", key)
			if err != nil {
				t.Fatal(err)
			}
			if date != want {
				t.Fatalf("date=%s want=%s", date, want)
			}
			c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "UTC"})
			if err := New(s.c).prepareContinuation(ctx, "", key); err != nil {
				t.Fatal(err)
			}
			date, err = New(s.c).openingDate(ctx, "", key)
			if err != nil || date != want {
				t.Fatalf("repeat backfill: %s %v", date, err)
			}
			c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
		})
	}
}
func chicagoLocation(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestFixPass5LeadCalendarErrors(t *testing.T) {
	s, c := reviewServer(t)
	id := newID()
	now := s.now()
	event := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic consult", "kind": "client_meeting", "starts_at": now.Format(time.RFC3339), "ends_at": now.Add(time.Hour).Format(time.RFC3339)})
	if _, err := s.c.DB.Exec(`INSERT INTO leads(id,source,step_reached,created_at,updated_at) VALUES ($1,'public','booking',$2,$2)`, id, now); err != nil {
		t.Fatal(err)
	}
	if err := s.insertBooking(context.Background(), id, "", "", event.JSON["id"].(string), "video", now, 30); err != nil {
		t.Fatal(err)
	}
	code := "scope_denied"
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code != "" {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": code})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"location": ""})
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	out, err := s.leadView(context.Background(), viewer{}, id)
	if err != nil || !strings.Contains(out["video_message"].(string), "permission") || strings.Contains(out["video_message"].(string), "Try again") {
		t.Fatalf("denied: %v %v", out, err)
	}
	code = ""
	if _, err := s.c.DB.Exec(`ALTER TABLE calendar_link_choices RENAME TO unavailable_calendar_choices`); err != nil {
		t.Fatal(err)
	}
	defer s.c.DB.Exec(`ALTER TABLE unavailable_calendar_choices RENAME TO calendar_link_choices`)
	if _, err := s.leadView(context.Background(), viewer{}, id); err == nil {
		t.Fatal("local database failure hidden")
	} else {
		var calendarErr *calendarReadError
		if errors.As(err, &calendarErr) {
			t.Fatal("database error labeled as calendar outage")
		}
	}
}

func TestFixPass5LegacySnapshots(t *testing.T) {
	s, _ := reviewServer(t)
	key := newID()
	path := "/api/v1/matters"
	ctx := context.Background()
	if _, err := s.c.DB.Exec(`INSERT INTO fixed_requests VALUES ('POST',$1,$2,$3)`, path, key, `{"name":"Avery Sample","opened_on":"2026-11-20"}`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		raw, _ := io.ReadAll(r.Body)
		if string(raw) != `{"name":"Avery Sample","opened_on":"2026-11-20"}` {
			t.Errorf("legacy body drifted: %s", raw)
		}
		writeJSON(w, http.StatusCreated, map[string]string{"id": newID()})
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	body := map[string]any{"name": "Riley Placeholder", "opened_on": "2026-11-25"}
	if err := s.callIdem(ctx, "POST", path, "", key, body, nil); !isInputCode(err, "idempotency_conflict") {
		t.Fatalf("changed legacy caller: %v", err)
	}
	if calls != 0 {
		t.Fatal("changed legacy input reached core")
	}
	body["name"] = "Avery Sample"
	if err := s.callIdem(ctx, "POST", path, "", key, body, nil); err != nil {
		t.Fatal(err)
	}
	body["opened_on"] = "2026-11-28"
	if err := New(s.c).callIdem(ctx, "POST", path, "", key, body, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls=%d", calls)
	}
}
