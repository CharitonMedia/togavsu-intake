package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestFixPass2DefiniteUnlinkedChoice(t *testing.T) {
	s, _ := reviewServer(t)
	ctx := context.Background()
	var linked atomic.Bool
	var queries atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/modules/contracts/meetings.provider.v1/providers" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		queries.Add(1)
		providers := []string{}
		if linked.Load() {
			providers = []string{"phone-zoom"}
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": providers})
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	start := s.now()
	key := newID()
	body, err := s.consultEventRequest(ctx, key, "", start, start.Add(time.Hour), "video", "synthetic-host")
	if err != nil || body["video"] == nil {
		t.Fatalf("unlinked result: %v %v", body, err)
	}
	linked.Store(true)
	body, err = s.consultEventRequest(ctx, key, "", start, start.Add(time.Hour), "video", "synthetic-host")
	if err != nil || body["video"] == nil || queries.Load() != 1 {
		t.Fatalf("saved phone create changed: %v %v queries=%d", body, err, queries.Load())
	}
	body, err = s.consultEventRequest(ctx, newID(), "", start, start.Add(time.Hour), "video", "synthetic-host")
	if err != nil || body["video"] != nil || queries.Load() != 2 {
		t.Fatalf("new linked choice: %v %v queries=%d", body, err, queries.Load())
	}
}

func TestFixPass2LegacyMoveRecomputesVideo(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	for i, kind := range []string{"pending_reset", "committed_reset", "pending_clear", "staff_cleared", "staff_added", "lost_sanitized", "changed_intent", "initialized_legacy"} {
		t.Run(kind, func(t *testing.T) {
			lead := newID()
			if _, err := s.c.DB.Exec(`INSERT INTO leads(id,matter_id,source,step_reached,created_at,updated_at) VALUES ($1,$2,'public','booking',$3,$3)`, lead, c.Open, s.now()); err != nil {
				t.Fatal(err)
			}
			start := s.now().AddDate(0, 0, 5+i).Truncate(time.Minute)
			end := start.Add(30 * time.Minute)
			format := "video"
			if kind == "staff_added" {
				format = "in_person"
			}
			create := consultEventBody(c.Open, start, end, format, c.Attorney.ID)
			event, err := s.createCalendarEvent(ctx, "", lead+":event", create)
			if err != nil {
				t.Fatal(err)
			}
			path := "/api/v1/calendar-events/" + event.ID
			reset := map[string]any{"requested": true, "host_user_id": c.Admin.ID, "provider": nil, "provider_meeting_id": nil}
			update := map[string]any{"starts_at": start.Add(time.Hour).Format(time.RFC3339), "ends_at": end.Add(time.Hour).Format(time.RFC3339), "video": reset}
			if kind == "pending_clear" {
				update["video"] = nil
			}
			oldKey := lead + ":legacy-move"
			if kind == "committed_reset" {
				if err := s.callIdem(ctx, http.MethodPatch, path, "", oldKey, update, nil); err != nil {
					t.Fatal(err)
				}
			}
			edit := map[string]any{"requested": false, "host_user_id": c.Admin.ID, "provider": "phone-zoom", "provider_meeting_id": "staff-sample"}
			var video any = edit
			if kind == "staff_cleared" {
				video = nil
			}
			if kind == "changed_intent" {
				// Intake can still change its unchanged host, but cannot reset the
				// provider assignment or a staff-cleared requested flag.
				edit["host_user_id"] = c.Attorney.ID
			}
			want := c.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": video, "location": "https://meet.example.test/staff"}).JSON
			rawCreate, _ := json.Marshal(create)
			rawUpdate, _ := json.Marshal(update)
			if _, err := s.c.DB.Exec(`INSERT INTO lead_calendar_events(lead_id,starts_at,ends_at,calendar_event_id) VALUES ($1,$2,$3,$4)`, lead, start, end, event.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.c.DB.Exec(`INSERT INTO lead_calendar_requests(lead_id,create_json,update_json,update_key) VALUES ($1,$2,$3,$4)`, lead, string(rawCreate), string(rawUpdate), oldKey); err != nil {
				t.Fatal(err)
			}
			if kind == "initialized_legacy" {
				raw, _ := json.Marshal(create["video"])
				if _, err := s.c.DB.Exec(`INSERT INTO lead_calendar_video_state(lead_id,last_json) VALUES ($1,$2)`, lead, string(raw)); err != nil {
					t.Fatal(err)
				}
			}
			host := c.Attorney.ID
			if kind == "changed_intent" {
				host = c.Admin.ID
				want["video"].(map[string]any)["host_user_id"] = host
			}
			if kind == "lost_sanitized" {
				transport := &lostMoveTransport{}
				transport.lose.Store(true)
				s.c.HTTP = &http.Client{Transport: transport}
				if _, err := s.publicCalendarEvent(ctx, lead, start, end, format, host); err == nil {
					t.Fatal("sanitized move response was not lost")
				}
				var raw, key string
				if err := s.c.DB.QueryRow(`SELECT update_json,update_key FROM lead_calendar_requests WHERE lead_id=$1`, lead).Scan(&raw, &key); err != nil {
					t.Fatal(err)
				}
				var sent map[string]any
				if err := json.Unmarshal([]byte(raw), &sent); err != nil {
					t.Fatal(err)
				}
				if _, ok := sent["video"]; ok || key == oldKey {
					t.Fatalf("legacy replay was not sanitized with a fresh key: %s %s", raw, key)
				}
			}
			for _, delta := range []time.Duration{0, 2 * time.Hour} {
				id, err := s.publicCalendarEvent(ctx, lead, start.Add(delta), end.Add(delta), format, host)
				if err != nil || id != event.ID {
					t.Fatalf("legacy recovery: %s %v", id, err)
				}
				got := c.Admin.Must(http.StatusOK, "GET", path, nil).JSON
				if !reflect.DeepEqual(got["video"], want["video"]) || got["location"] != want["location"] {
					t.Fatalf("legacy reset overwrote video: want=%v got=%v", want, got)
				}
				if !mustParseFixPass2(t, got["starts_at"].(string)).Equal(start.Add(delta)) {
					t.Fatalf("move was lost: %v", got)
				}
			}
			if c.Count(`SELECT count(*) FROM core.calendar_events WHERE id=$1`, event.ID) != 1 {
				t.Fatal("upgrade replay duplicated event")
			}
		})
	}
}

func mustParseFixPass2(t *testing.T, raw string) time.Time {
	t.Helper()
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestFixPass3OnlyDirectVideoWithoutLocationHasMessage(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	start := s.now().AddDate(0, 0, 5)
	for _, owner := range []string{"phone", "direct", "legacy"} {
		key := newID()
		if owner != "legacy" {
			if _, err := s.c.DB.Exec(`INSERT INTO calendar_link_choices(workflow_key,direct) VALUES ($1,$2)`, key, owner == "direct"); err != nil {
				t.Fatal(err)
			}
		}
		event, err := s.createCalendarEvent(ctx, "", key+":event", consultEventBody(c.Open, start, start.Add(time.Hour), "video", c.Attorney.ID))
		if err != nil {
			t.Fatal(err)
		}
		join, message, err := s.directVideoLink(ctx, key, "", event.ID, start, 60)
		if err != nil || join != "" || (message != "") != (owner == "direct") {
			t.Fatalf("owner=%s has incorrect staff message: join=%q message=%q err=%v", owner, join, message, err)
		}
		c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+event.ID, map[string]any{"location": "https://meet.example.test/staff"})
		join, message, err = s.directVideoLink(ctx, key, "", event.ID, start, 60)
		if err != nil || join != "https://meet.example.test/staff" || message != "" {
			t.Fatalf("owner=%s lost staff link: %q %q %v", owner, join, message, err)
		}
		var n int
		if err := s.c.DB.QueryRow(`SELECT count(*) FROM calendar_direct_links WHERE calendar_event_id=$1`, event.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("extra direct request: %d %v", n, err)
		}
	}
}
