package intake

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

type pass4LostWrite struct {
	path     string
	lose     atomic.Bool
	failZone atomic.Bool
	mu       sync.Mutex
	bodies   map[string][][]byte
}

func (f *pass4LostWrite) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	if f.failZone.Load() && (r.URL.Path == "/api/v1/firm-profile" || r.URL.Path == "/api/v1/settings/firm.time_zone") {
		return nil, errors.New("synthetic firm zone outage")
	}
	key := r.Header.Get("Idempotency-Key")
	if r.Body != nil && key != "" {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		f.mu.Lock()
		if f.bodies == nil {
			f.bodies = map[string][][]byte{}
		}
		f.bodies[key] = append(f.bodies[key], raw)
		f.mu.Unlock()
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && r.Method == http.MethodPost && r.URL.Path == f.path && resp.StatusCode < http.StatusBadRequest && f.lose.CompareAndSwap(true, false) {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return nil, errors.New("synthetic lost committed response")
	}
	return resp, err
}
func (f *pass4LostWrite) unchanged(t *testing.T, key string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	bs := f.bodies[key]
	if len(bs) != 2 || !bytes.Equal(bs[0], bs[1]) {
		t.Fatalf("changed request %s: %q", key, bs)
	}
}

func TestFixPass4StaffRetryTerms(t *testing.T) {
	for _, scenario := range []string{"midnight", "UTC fallback", "cash fee", "calendar settings"} {
		t.Run(scenario, func(t *testing.T) {
			s, c := reviewServer(t)
			now := time.Date(2026, 11, 25, 23, 59, 0, 0, time.UTC)
			loc, err := time.LoadLocation("America/Chicago")
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "midnight" {
				now = time.Date(2026, 11, 25, 23, 59, 0, 0, loc)
			}
			s.c.Now = func() time.Time { return now }
			tok := c.ContextFor(coretest.Staff, ID, "")
			v := viewer{Token: tok, UserID: c.Staff.ID, Roles: []string{"staff"}}
			c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.consult_fee_cents", map[string]any{"value": 15000})
			in := phoneRequest{IdempotencyKey: newID(), First: "Avery", Last: "Sample", Email: "avery@example.test", Phone: "+15555550123", PracticeAreaID: c.PracticeArea, Method: "pro_bono"}
			path, suffix := "/api/v1/matters", ":matter"
			if scenario == "cash fee" {
				in.Method = "cash"
				path, suffix = "/api/v1/payments", ":pay"
			}
			if scenario == "calendar settings" {
				slots, err := s.offerSlots(context.Background(), tok, false, "", "")
				if err != nil || len(slots) == 0 {
					t.Fatalf("slots: %v", err)
				}
				in.Date, in.Time, in.Format = slots[0].Date, slots[0].Time, "in_person"
				path, suffix = "/api/v1/calendar-events", ":event"
			}
			transport := &pass4LostWrite{path: path}
			transport.lose.Store(true)
			transport.failZone.Store(scenario == "UTC fallback")
			s.c.HTTP = &http.Client{Transport: transport}
			before := c.Count(`SELECT count(*) FROM core.matters`)
			if scenario == "UTC fallback" {
				if _, err := s.takeCall(context.Background(), v, in); err == nil || !transport.lose.Load() {
					t.Fatalf("zone outage wrote a matter: %v", err)
				}
				if c.Count(`SELECT count(*) FROM mod_intake.continuation_openings WHERE workflow_key=$1`, in.IdempotencyKey) != 0 || c.Count(`SELECT count(*) FROM core.matters`) != before {
					t.Fatal("zone outage fixed an opening date or wrote a matter")
				}
				transport.failZone.Store(false)
			}
			if _, err := s.takeCall(context.Background(), v, in); err == nil || transport.lose.Load() {
				t.Fatalf("write response was not lost: %v", err)
			}
			var opened string
			if err := s.c.DB.QueryRow(`SELECT opened_on::text FROM continuation_openings WHERE workflow_key=$1`, in.IdempotencyKey).Scan(&opened); err != nil {
				t.Fatal(err)
			}
			expected := now.In(loc).Format(time.DateOnly)
			if opened != expected {
				t.Fatalf("opened=%s want=%s", opened, expected)
			}
			transport.failZone.Store(false)
			if scenario == "midnight" {
				now = now.Add(2 * time.Minute)
			}
			c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.consult_fee_cents", map[string]any{"value": 25000})
			c.Admin.Must(http.StatusOK, "PUT", "/api/v1/modules/intake/settings", map[string]string{"standard_duration_minutes": "45"})
			// Also change the firm zone between calendar sends; the original event's
			// timestamps and duration must drive the local booking and link request.
			if scenario == "calendar settings" {
				c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "UTC"})
			}
			restarted := New(s.c)
			out, err := restarted.takeCall(context.Background(), v, in)
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if _, err := restarted.takeCall(context.Background(), v, in); err != nil {
				t.Fatalf("replay: %v", err)
			}
			if c.Count(`SELECT count(*) FROM core.matters`) != before+1 {
				t.Fatal("retry duplicated matter")
			}
			got := c.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+out["matter_id"].(string), nil)
			if got.JSON["opened_on"] != expected {
				t.Fatalf("matter date drifted: %s", got.Body)
			}
			transport.unchanged(t, in.IdempotencyKey+suffix)
			if scenario == "cash fee" {
				if c.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND amount_cents=15000`, out["matter_id"]) != 1 {
					t.Fatal("cash retry changed fee")
				}
			}
			if scenario == "calendar settings" {
				event := c.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+out["calendar_event_id"].(string), nil)
				var start time.Time
				var duration int
				if err := s.c.DB.QueryRow(`SELECT starts_at,duration_minutes FROM bookings WHERE calendar_event_id=$1`, out["calendar_event_id"]).Scan(&start, &duration); err != nil {
					t.Fatal(err)
				}
				if duration != 30 || start.Format(time.RFC3339) != event.JSON["starts_at"] {
					t.Fatalf("booking drifted: %s %d / %s", start, duration, event.Body)
				}
			}
		})
	}
}

// Verify the shared boundary covers every non-secret fixed-key operation, not
// just opened_on. Snapshots commit before HTTP and survive a server restart.
func TestFixPass4AllFixedRequestBodies(t *testing.T) {
	s, _ := reviewServer(t)
	s.c.DB.SetMaxOpenConns(1)
	for _, path := range []string{"contacts", "contact-phones", "contact-emails", "matters", "matter-parties", "payments", "payments/processor-initializations", "calendar-events", "events", "notes", "conflict-records", "client-access"} {
		t.Run(path, func(t *testing.T) {
			key := newID()
			full := "/api/v1/" + path
			calls := 0
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				raw, _ := io.ReadAll(r.Body)
				var saved string
				if err := s.c.DB.QueryRow(`SELECT derived_json FROM retry_requests WHERE method=$1 AND path=$2 AND idempotency_key=$3`, http.MethodPost, full, key).Scan(&saved); err != nil {
					t.Error(err)
				}
				if string(raw) != `{"value":"original"}` || saved != `{}` {
					t.Errorf("request not from committed snapshot: %s / %s", raw, saved)
				}
				if calls == 1 {
					http.Error(w, "Synthetic committed response loss", http.StatusServiceUnavailable)
					return
				}
				writeJSON(w, http.StatusCreated, map[string]any{"id": key})
			}))
			defer fake.Close()
			s.c.Core = fake.URL
			if err := s.callIdem(context.Background(), http.MethodPost, full, "", key, map[string]any{"value": "original"}, nil); err == nil {
				t.Fatal("failure missing")
			}
			restarted := New(s.c)
			if err := restarted.callIdem(context.Background(), http.MethodPost, full, "", key, map[string]any{"value": "changed"}, nil); !isInputCode(err, "idempotency_conflict") {
				t.Fatalf("changed input: %v", err)
			}
			if calls != 1 {
				t.Fatalf("conflict reached core: %d", calls)
			}
			if err := restarted.callIdem(context.Background(), http.MethodPost, full, "", key, map[string]any{"value": "original"}, nil); err != nil {
				t.Fatal(err)
			}
			if calls != 2 {
				t.Fatalf("calls=%d", calls)
			}
		})
	}
}
