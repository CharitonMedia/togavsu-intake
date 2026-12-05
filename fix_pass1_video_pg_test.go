package intake

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type lostMoveTransport struct {
	lose       atomic.Bool
	loseCreate atomic.Bool
}

func (l *lostMoveTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && (r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/calendar-events/") && l.lose.CompareAndSwap(true, false) || r.Method == http.MethodPost && r.URL.Path == "/api/v1/calendar-events" && l.loseCreate.CompareAndSwap(true, false)) {
		resp.Body.Close()
		return nil, errors.New("synthetic lost move response")
	}
	return resp, err
}

func TestFixPass1VideoStaffEditsSurviveRetryAndRebook(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	for i, kind := range []string{"host", "requested", "in_person", "cleared", "lost_patch"} {
		t.Run(kind, func(t *testing.T) {
			lead := newID()
			if _, err := s.c.DB.Exec(`INSERT INTO leads(id,matter_id,source,step_reached,created_at,updated_at) VALUES ($1,$2,'public','booking',$3,$3)`, lead, c.Open, s.now()); err != nil {
				t.Fatal(err)
			}
			start := s.now().AddDate(0, 0, 5+i).Truncate(time.Minute)
			end := start.Add(30 * time.Minute)
			format := "video"
			if kind == "in_person" {
				format = "in_person"
			}
			event, err := s.publicCalendarEvent(ctx, lead, start, end, format, c.Attorney.ID)
			if err != nil {
				t.Fatal(err)
			}
			path := "/api/v1/calendar-events/" + event
			host := c.Attorney.ID
			if kind == "lost_patch" {
				transport := &lostMoveTransport{}
				transport.lose.Store(true)
				s.c.HTTP = &http.Client{Transport: transport}
				if _, err = s.publicCalendarEvent(ctx, lead, start.Add(time.Hour), end.Add(time.Hour), "video", c.Admin.ID); err == nil {
					t.Fatal("move response was not lost")
				}
				host = c.Admin.ID
			}
			var edit any
			switch kind {
			case "host", "lost_patch":
				edit = map[string]any{"host_user_id": c.Admin.ID}
				if kind == "lost_patch" {
					edit = map[string]any{"host_user_id": c.Attorney.ID, "requested": false}
				}
			case "requested":
				edit = map[string]any{"requested": false}
			case "in_person":
				edit = map[string]any{"requested": true, "host_user_id": c.Admin.ID, "provider": "phone-zoom", "provider_meeting_id": "staff-sample"}
			case "cleared":
				edit = nil
			}
			changed := c.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": edit, "location": "https://meet.example.test/staff"}).JSON
			for _, delta := range []time.Duration{0, 2 * time.Hour} {
				id, err := s.publicCalendarEvent(ctx, lead, start.Add(delta), end.Add(delta), format, host)
				if err != nil || id != event {
					t.Fatalf("retry/rebook id=%s err=%v", id, err)
				}
				got := c.Admin.Must(http.StatusOK, "GET", path, nil).JSON
				if !reflect.DeepEqual(got["video"], changed["video"]) || got["location"] != changed["location"] {
					t.Fatalf("staff edit overwritten: want=%v got=%v", changed, got)
				}
			}
			if c.Count(`SELECT count(*) FROM core.calendar_events WHERE id=$1`, event) != 1 {
				t.Fatal("rebooking duplicated event")
			}
		})
	}
}

func TestFixPass1StaffEditsBeforeLostCreateRecovery(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	for i, format := range []string{"video", "in_person"} {
		lead := newID()
		if _, err := s.c.DB.Exec(`INSERT INTO leads(id,matter_id,source,step_reached,created_at,updated_at) VALUES ($1,$2,'public','booking',$3,$3)`, lead, c.Open, s.now()); err != nil {
			t.Fatal(err)
		}
		start := s.now().AddDate(0, 0, 7+i).Truncate(time.Minute)
		end := start.Add(30 * time.Minute)
		transport := &lostMoveTransport{}
		transport.loseCreate.Store(true)
		s.c.HTTP = &http.Client{Transport: transport}
		if _, err := s.publicCalendarEvent(ctx, lead, start, end, format, c.Attorney.ID); err == nil {
			t.Fatal("create response was not lost")
		}
		listed := c.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events?from_time="+start.Format(time.RFC3339)+"&to_time="+end.Format(time.RFC3339), nil)
		events := listed.JSON["data"].([]any)
		if len(events) != 1 {
			t.Fatalf("lost create events: %s", listed.Body)
		}
		event := events[0].(map[string]any)["id"].(string)
		path := "/api/v1/calendar-events/" + event
		changed := c.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": map[string]any{"requested": false, "host_user_id": c.Admin.ID, "provider": "phone-zoom", "provider_meeting_id": "staff-sample"}, "location": "https://meet.example.test/staff"}).JSON
		for _, delta := range []time.Duration{0, time.Hour} {
			id, err := s.publicCalendarEvent(ctx, lead, start.Add(delta), end.Add(delta), format, c.Attorney.ID)
			if err != nil || id != event {
				t.Fatalf("recovered create: id=%s err=%v", id, err)
			}
			got := c.Admin.Must(http.StatusOK, "GET", path, nil).JSON
			if !reflect.DeepEqual(got["video"], changed["video"]) || got["location"] != changed["location"] {
				t.Fatalf("lost create recovery overwrote staff video: %v", got)
			}
		}
	}
}

func TestFixPass1DirectLinkPreservesStaffMeeting(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	for i, video := range []bool{false, true} {
		lead := newID()
		if _, err := s.c.DB.Exec(`INSERT INTO leads(id,matter_id,source,step_reached,created_at,updated_at) VALUES ($1,$2,'public','booking',$3,$3)`, lead, c.Open, s.now()); err != nil {
			t.Fatal(err)
		}
		start := s.now().AddDate(0, 0, 9+i).Truncate(time.Minute)
		event, err := s.publicCalendarEvent(ctx, lead, start, start.Add(30*time.Minute), "in_person", "")
		if err != nil {
			t.Fatal(err)
		}
		// Model a direct-owned create before link completion, followed by a staff
		// edit while its response is being recovered.
		if _, err := s.c.DB.Exec(`INSERT INTO calendar_link_choices(workflow_key,direct) VALUES ($1,true)`, lead); err != nil {
			t.Fatal(err)
		}
		patch := map[string]any{"location": "https://meet.example.test/staff"}
		if video {
			patch = map[string]any{"video": map[string]any{"requested": true, "host_user_id": c.Admin.ID}}
		}
		path := "/api/v1/calendar-events/" + event
		want := c.Admin.Must(http.StatusOK, "PATCH", path, patch).JSON
		if _, _, err := s.directVideoLink(ctx, lead, "", event, start, 30); err != nil {
			t.Fatal(err)
		}
		got := c.Admin.Must(http.StatusOK, "GET", path, nil).JSON
		if got["location"] != want["location"] || !reflect.DeepEqual(got["video"], want["video"]) {
			t.Fatalf("staff meeting changed: %v", got)
		}
		var n int
		if err := s.c.DB.QueryRow(`SELECT count(*) FROM calendar_direct_links WHERE calendar_event_id=$1`, event).Scan(&n); err != nil || n != 0 {
			t.Fatalf("direct meeting started after staff edit: %d %v", n, err)
		}
	}
}
