package acceptance

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestIntake2IAllDayOccupancy(t *testing.T) {
	k := installedAt(t, time.Date(2026, 3, 6, 16, 0, 0, 0, time.UTC))
	k.firm()
	k.enablePublic()
	day := time.Date(2026, 3, 13, 0, 0, 0, 0, chicago())
	// A hidden title is never available to classify a video day. Both ordinary
	// and hidden all-day intervals follow the same non-blocking rule.
	for _, matter := range []string{k.Open, k.Walled} {
		k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
			"title": "Private all-day sample", "kind": "other", "matter_id": matter, "all_day": true,
			"starts_at": day.Format(time.RFC3339), "ends_at": day.AddDate(0, 0, 1).Format(time.RFC3339),
		})
	}
	assertDay := func(video bool) {
		t.Helper()
		count := 0
		for _, sl := range k.slots(false) {
			if sl.Date != day.Format(time.DateOnly) {
				continue
			}
			count++
			if sl.Video != video || video && sl.Format != "video" {
				t.Fatalf("all-day rule: %+v", sl)
			}
		}
		if count == 0 {
			t.Fatal("all-day intervals blocked the day")
		}
	}
	assertDay(false)
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"title": "Video only", "kind": "other", "all_day": true,
		"starts_at": day.Format(time.RFC3339), "ends_at": day.AddDate(0, 0, 1).Format(time.RFC3339),
	})
	assertDay(true)
	start := day.Add(9 * time.Hour)
	k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"title": "Private timed sample", "kind": "block", "matter_id": k.Walled,
		"starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339),
	})
	p := k.public("SyntheticAllDay/2026")
	p.start()
	for _, r := range []coretest.Resp{
		k.do(coretest.Staff, "GET", "/api/slots", "", nil),
		p.do("GET", "/p/intake/api/public/slots?step_token="+url.QueryEscape(p.tok), nil),
	} {
		k.want(r, http.StatusOK)
		var body struct {
			Slots []slot `json:"slots"`
		}
		k.decode(r, &body)
		var later bool
		for _, sl := range body.Slots {
			if sl.Date != day.Format(time.DateOnly) {
				continue
			}
			if sl.Time < "10:00" {
				t.Fatalf("timed walled interval offered: %+v", sl)
			}
			later = true
			if !sl.Video {
				t.Fatal("visible video-day marker lost")
			}
		}
		if !later {
			t.Fatal("timed interval blocked the whole day")
		}
		if strings.Contains(r.Body, k.Walled) || strings.Contains(r.Body, "Private") {
			t.Fatal("wall details leaked")
		}
	}
}

func TestIntake2IDeactivatedSoleAttendee(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	pick := k.slots(false)[0]
	event := k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"matter_id": k.Walled, "title": "Private inactive sample", "kind": "block",
		"starts_at": pick.Start, "ends_at": mustTime(pick.Start).Add(time.Hour).Format(time.RFC3339),
		"attendee_user_ids": []string{k.Staff.ID},
	})
	k.Admin.Must(http.StatusOK, "POST", "/api/v1/users/"+k.Staff.ID+"/deactivate", nil)
	// Per-user busy reads retain their attendee filter, even for wall members.
	// The deactivated sole attendee makes this a service occupancy interval.
	query := url.Values{"view": {"busy"}, "user_id": {k.Attorney.ID}, "from_time": {pick.Start}, "to_time": {mustTime(pick.Start).Add(time.Hour).Format(time.RFC3339)}}
	for _, caller := range []*coretest.Client{k.ModuleClient("intake"), k.Admin.Client, k.Attorney.Client} {
		got := caller.Must(http.StatusOK, "GET", "/api/v1/calendar-events?"+query.Encode(), nil)
		if !reflect.DeepEqual(got.JSON["data"], []any{}) {
			t.Fatalf("unassigned walled event in per-user busy intervals: %s", got.Body)
		}
	}
	query.Set("view", "occupancy")
	query.Del("user_id")
	got := k.ModuleClient("intake").Must(http.StatusOK, "GET", "/api/v1/calendar-events?"+query.Encode(), nil)
	want := []any{map[string]any{"starts_at": event.JSON["starts_at"], "ends_at": event.JSON["ends_at"], "all_day": false}}
	if !reflect.DeepEqual(got.JSON["data"], want) {
		t.Fatalf("inactive attendee service occupancy: %s", got.Body)
	}
	for _, query := range []string{"", "?attorney_user_id=" + k.Attorney.ID} {
		r := k.want(k.do(coretest.Attorney, "GET", "/api/slots"+query, "", nil), http.StatusOK)
		if strings.Contains(r.Body, pick.Start) || strings.Contains(r.Body, k.Walled) || strings.Contains(r.Body, "Private inactive") {
			t.Fatalf("inactive attendee occupancy: %s", r.Body)
		}
	}
	before := k.matters()
	body := k.phoneBody(phoneIn{date: pick.Date, clock: pick.Time, email: k.email("inactive"), phone: k.phone(), method: "pro_bono", key: "inactive-sample"})
	r := k.want(k.do(coretest.Attorney, "POST", "/api/phone-intake", "", body), http.StatusConflict)
	if k.code(r) != "slot_unavailable" || k.matters() != before {
		t.Fatalf("booked over inactive attendee: %s", r.Body)
	}
	p := k.public("SyntheticInactive/2026")
	p.start()
	k.want(p.lead(k.email("inactive-public"), k.phone(), "Avery", "Sample"), http.StatusCreated)
	r = k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "date": pick.Date, "time": pick.Time, "format": "in_person"}), http.StatusConflict)
	if k.code(r) != "slot_unavailable" {
		t.Fatalf("public booked over inactive attendee: %s", r.Body)
	}
}
