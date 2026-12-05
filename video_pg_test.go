package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestIntake2IVideoFormatAndHostChanges(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	lead := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO leads(id,matter_id,source,step_reached,created_at,updated_at) VALUES ($1,$2,'public','booking',$3,$3)`, lead, c.Open, s.now()); err != nil {
		t.Fatal(err)
	}
	start := s.now().AddDate(0, 0, 5).Truncate(time.Minute)
	end := start.Add(30 * time.Minute)
	event, err := s.publicCalendarEvent(ctx, lead, start, end, "in_person", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, choice := range []struct{ format, host string }{
		{"video", c.Attorney.ID}, {"in_person", ""}, {"video", c.Attorney.ID},
	} {
		id, err := s.publicCalendarEvent(ctx, lead, start, end, choice.format, choice.host)
		if err != nil || id != event {
			t.Fatalf("rebook %s: id=%s err=%v", choice.format, id, err)
		}
		got := c.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil)
		if choice.format == "video" {
			want := map[string]any{"requested": true, "provider": nil, "host_user_id": c.Attorney.ID, "provider_meeting_id": nil}
			if !reflect.DeepEqual(got.JSON["video"], want) {
				t.Fatalf("video toggle: %v", got.JSON)
			}
		} else if got.JSON["video"] != nil {
			t.Fatal("non-video rebooking retained video intent")
		}
	}
	// The create snapshot is immutable across later video choices.
	var raw string
	if err := s.c.DB.QueryRow(`SELECT create_json FROM lead_calendar_requests WHERE lead_id=$1`, lead).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var original map[string]any
	if err := json.Unmarshal([]byte(raw), &original); err != nil {
		t.Fatal(err)
	}
	if _, ok := original["video"]; ok {
		t.Fatal("rebooking rewrote original non-video create")
	}
	if c.Count(`SELECT count(*) FROM core.calendar_events WHERE id=$1`, event) != 1 {
		t.Fatal("rebooking duplicated event")
	}
}

func TestIntake2IFix1VideoMetadataRebooking(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	lead := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO leads(id,matter_id,source,step_reached,created_at,updated_at) VALUES ($1,$2,'public','booking',$3,$3)`, lead, c.Open, s.now()); err != nil {
		t.Fatal(err)
	}
	start := s.now().AddDate(0, 0, 5).Truncate(time.Minute)
	end := start.Add(30 * time.Minute)
	event, err := s.publicCalendarEvent(ctx, lead, start, end, "video", c.Attorney.ID)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/calendar-events/" + event
	readUpdate := func() map[string]any {
		t.Helper()
		var raw string
		if err := s.c.DB.QueryRow(`SELECT update_json FROM lead_calendar_requests WHERE lead_id=$1`, lead).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	move := func(format, host string) map[string]any {
		t.Helper()
		start, end = start.Add(time.Hour), end.Add(time.Hour)
		id, err := s.publicCalendarEvent(ctx, lead, start, end, format, host)
		if err != nil || id != event {
			t.Fatalf("rebooking: id=%s err=%v", id, err)
		}
		return c.Admin.Must(http.StatusOK, "GET", path, nil).JSON
	}
	assignMeeting := func() map[string]any {
		t.Helper()
		// Partial phone writes must retain intake's requested flag and host.
		return c.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{
			"video":    map[string]any{"provider": "phone-zoom", "provider_meeting_id": "synthetic-meeting"},
			"location": "https://meet.example.test/sample",
		}).JSON
	}
	assigned := assignMeeting()
	wantAssigned := map[string]any{"requested": true, "provider": "phone-zoom", "host_user_id": c.Attorney.ID, "provider_meeting_id": "synthetic-meeting"}
	if !reflect.DeepEqual(assigned["video"], wantAssigned) {
		t.Fatalf("partial phone update lost booking fields: %v", assigned)
	}
	got := move("video", c.Attorney.ID)
	if !reflect.DeepEqual(got["video"], wantAssigned) || got["location"] != assigned["location"] {
		t.Fatalf("ordinary move lost meeting: %v", got)
	}
	if _, present := readUpdate()["video"]; present {
		t.Fatal("ordinary move must omit video to preserve concurrent phone updates")
	}
	// An unchanged host may remain after deactivation during event recovery.
	c.Admin.Must(http.StatusOK, "POST", "/api/v1/users/"+c.Attorney.ID+"/deactivate", nil)
	got = move("video", c.Attorney.ID)
	if !reflect.DeepEqual(got["video"], wantAssigned) {
		t.Fatalf("unchanged inactive host lost: %v", got)
	}
	// Exercise the calendar continuation directly with another active core
	// host; the booking entrypoints separately require an active attorney.
	got = move("video", c.Admin.ID)
	wantReset := map[string]any{"requested": true, "provider": "phone-zoom", "host_user_id": c.Admin.ID, "provider_meeting_id": "synthetic-meeting"}
	if !reflect.DeepEqual(got["video"], wantReset) || !reflect.DeepEqual(readUpdate()["video"], map[string]any{"host_user_id": c.Admin.ID}) {
		t.Fatalf("host change must preserve fields owned by phone: %v", got)
	}
	assignMeeting()
	c.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": map[string]any{"requested": nil}})
	got = move("video", c.Admin.ID)
	wantReset["requested"] = false
	if !reflect.DeepEqual(got["video"], wantReset) {
		t.Fatalf("staff-cleared intent must survive rebooking: %v", got)
	}
	assignMeeting()
	got = move("telephone", "")
	update := readUpdate()
	wantReset["host_user_id"] = nil
	if !reflect.DeepEqual(update["video"], map[string]any{"host_user_id": nil}) || !reflect.DeepEqual(got["video"], wantReset) {
		t.Fatalf("switching away must clear only intake-owned fields: update=%v stored=%v", update, got)
	}
	if c.Count(`SELECT count(*) FROM core.calendar_events WHERE id=$1`, event) != 1 {
		t.Fatal("metadata updates duplicated the calendar event")
	}
}
