package intake

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFixPass3ProviderRefusals(t *testing.T) {
	s, _ := reviewServer(t)
	for _, tc := range []struct {
		code     string
		status   int
		definite bool
	}{
		{"validation", 422, true}, {"scope_denied", 403, true}, {"forbidden", 403, true},
		{"contract_unlinked", 409, true}, {"not_found", 404, true}, {"payload_too_large", 413, true},
		{"idempotency_conflict", 409, true}, {"conflict", 409, false}, {"too_large", 413, false},
		{"unknown", 400, false}, {"scope_denied", 503, false},
	} {
		t.Run(tc.code+http.StatusText(tc.status), func(t *testing.T) {
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/modules/contracts/meetings.provider.v1/providers" {
					t.Errorf("unexpected path: %s", r.URL.Path)
				}
				writeJSON(w, tc.status, map[string]any{"code": tc.code, "detail": "Synthetic broker refusal"})
			}))
			defer fake.Close()
			s.c.Core = fake.URL
			key := newID()
			body, err := s.consultEventRequest(context.Background(), key, "", s.now(), s.now().Add(time.Hour), "video", "synthetic-host")
			var choices int
			if queryErr := s.c.DB.QueryRow(`SELECT count(*) FROM calendar_link_choices WHERE workflow_key=$1`, key).Scan(&choices); queryErr != nil {
				t.Fatal(queryErr)
			}
			if tc.definite {
				if err != nil || body["video"] == nil || choices != 1 {
					t.Fatalf("definite refusal blocked phone path: %v %v choices=%d", body, err, choices)
				}
			} else if err == nil || choices != 0 {
				t.Fatalf("uncertain refusal saved an owner: %v choices=%d", err, choices)
			}
		})
	}
}

func TestFixPass3LostFirstMoveRetainsHostOwnership(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	lead := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO leads(id,matter_id,source,step_reached,created_at,updated_at) VALUES ($1,$2,'public','booking',$3,$3)`, lead, c.Open, s.now()); err != nil {
		t.Fatal(err)
	}
	start := s.now().AddDate(0, 0, 5).Truncate(time.Minute)
	end := start.Add(30 * time.Minute)
	transport := &lostMoveTransport{}
	s.c.HTTP = &http.Client{Transport: transport}
	transport.loseCreate.Store(true)
	if _, err := s.publicCalendarEvent(ctx, lead, start, end, "video", c.Attorney.ID); err == nil {
		t.Fatal("create response was not lost")
	}
	transport.lose.Store(true)
	if _, err := s.publicCalendarEvent(ctx, lead, start.Add(time.Hour), end.Add(time.Hour), "video", c.Admin.ID); err == nil {
		t.Fatal("first move response was not lost")
	}
	var event, key, raw, applied string
	if err := s.c.DB.QueryRow(`SELECT e.calendar_event_id,r.update_key,r.update_json,v.applied_update_key FROM lead_calendar_events e JOIN lead_calendar_requests r USING(lead_id) JOIN lead_calendar_video_state v USING(lead_id) WHERE lead_id=$1`, lead).Scan(&event, &key, &raw, &applied); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, lead+calendarMoveVersion) || applied != "" {
		t.Fatalf("first move not marked before PATCH: key=%q applied=%q", key, applied)
	}
	last, err := s.recoverCalendarMove(ctx, lead, event)
	if err != nil || last["host_user_id"] != c.Admin.ID {
		t.Fatalf("lost first move lost host ownership: %v %v", last, err)
	}
	var replayKey, replayRaw string
	if err := s.c.DB.QueryRow(`SELECT update_key,update_json FROM lead_calendar_requests WHERE lead_id=$1`, lead).Scan(&replayKey, &replayRaw); err != nil {
		t.Fatal(err)
	}
	if replayKey != key || replayRaw != raw {
		t.Fatalf("new move was sanitized: %q %s -> %q %s", key, raw, replayKey, replayRaw)
	}
	for _, host := range []string{c.Attorney.ID, c.Admin.ID} {
		id, err := s.publicCalendarEvent(ctx, lead, start.Add(2*time.Hour), end.Add(2*time.Hour), "video", host)
		if err != nil || id != event {
			t.Fatalf("subsequent move: %s %v", id, err)
		}
		got := c.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil)
		video, _ := got.JSON["video"].(map[string]any)
		if video["host_user_id"] != host {
			t.Fatalf("intake stopped managing host: %s", got.Body)
		}
	}
	if c.Count(`SELECT count(*) FROM core.calendar_events WHERE matter_id=$1`, c.Open) != 1 {
		t.Fatal("lost responses duplicated calendar event")
	}
}
