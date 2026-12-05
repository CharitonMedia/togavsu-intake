package acceptance

import (
	"net/http"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// MOD-ITK-15: booking offers only slots the rules and the core calendar allow, in the
// firm's zone, across a daylight saving change.
func TestMODITK15Booking(t *testing.T) {
	// Friday 6 March 2026 10:00 America/Chicago (CST, UTC-6). Sunday 8 March is the spring-forward.
	now := time.Date(2026, 3, 6, 16, 0, 0, 0, time.UTC)
	k := installedAt(t, now)
	k.firm()
	k.setSetting("standard_window_days", "34")
	k.setSetting("slot_grid_minutes", "15")
	loc := chicago()

	emergency := k.slots(true)
	standard := k.slots(false)
	if len(emergency) == 0 || len(standard) == 0 {
		t.Fatal("booking returned no slots")
	}
	var sawCST, sawCDT bool
	for _, s := range emergency {
		start := mustTime(s.Start)
		local := start.In(loc)
		if local.Format(time.DateOnly) != s.Date {
			t.Fatalf("slot date %s is not the Chicago date of %s", s.Date, s.Start)
		}
		if local.Weekday() == time.Saturday || local.Weekday() == time.Sunday {
			t.Fatalf("weekend slot %s", s.Date)
		}
		if local.Minute()%15 != 0 || local.Second() != 0 {
			t.Fatalf("slot %s is off the 15-minute grid", s.Start)
		}
		switch s.Date {
		case "2026-03-06":
			sawCST = true
			if local.Hour() < 10 {
				t.Fatalf("emergency slot before now: %s", s.Start)
			}
			_, off := local.Zone()
			if off != -6*3600 {
				t.Fatalf("March 6 offset %d", off)
			}
		case "2026-03-07", "2026-03-08":
			t.Fatalf("weekend emergency slot %s", s.Date)
		}
		if s.Date >= "2026-03-09" && s.Date <= "2026-03-10" {
			_, off := local.Zone()
			if off != -5*3600 {
				t.Fatalf("after the spring-forward, %s offset %d", s.Date, off)
			}
			sawCDT = true
		}
		if s.Date > "2026-03-10" {
			t.Fatalf("emergency slot outside four days: %s", s.Date)
		}
	}
	if !sawCST || !sawCDT {
		t.Fatal("emergency slots do not cross the daylight saving change")
	}
	for _, s := range standard {
		if s.Date < "2026-03-13" {
			t.Fatalf("standard slot before the 5th business day: %s", s.Date)
		}
		if s.Date > "2026-04-09" {
			t.Fatalf("standard slot outside the 34-day window: %s", s.Date)
		}
		if mustTime(s.Start).In(loc).Format(time.DateOnly) != s.Date {
			t.Fatalf("standard date %s for %s", s.Date, s.Start)
		}
	}

	// A core calendar block removes that slot. An all-day event titled with the video-day
	// setting leaves the day bookable and video only.
	target := ""
	for _, s := range standard {
		if s.Date == "2026-03-16" {
			target = s.Start
			break
		}
	}
	if target == "" {
		t.Fatal("no standard slot on 16 March 2026")
	}
	end := mustTime(target).Add(30 * time.Minute).UTC().Format(time.RFC3339)
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"title": "Held", "kind": "block", "starts_at": target, "ends_at": end,
	})
	for _, s := range k.slots(false) {
		if s.Start == target {
			t.Fatalf("the blocked slot is still offered: %s", target)
		}
	}
	day := time.Date(2026, 3, 13, 0, 0, 0, 0, loc)
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"title": "Video only", "kind": "other", "all_day": true,
		"starts_at": day.UTC().Format(time.RFC3339), "ends_at": day.Add(24 * time.Hour).UTC().Format(time.RFC3339),
	})
	videoDay := 0
	for _, s := range k.slots(false) {
		if s.Date != "2026-03-13" {
			continue
		}
		videoDay++
		if s.Format != "video" || !s.Video {
			t.Fatalf("video-only day offers %s video=%v", s.Format, s.Video)
		}
	}
	if videoDay == 0 {
		t.Fatal("the video-only day offers no slots")
	}

	k.setSetting("standard_window_days", "120")
	holidays := map[string]bool{"2026-05-25": true, "2026-06-19": true, "2026-07-03": true}
	var may26 bool
	for _, s := range k.slots(false) {
		if holidays[s.Date] {
			t.Fatalf("federal holiday is bookable: %s", s.Date)
		}
		local := mustTime(s.Start).In(loc)
		if local.Weekday() == time.Saturday || local.Weekday() == time.Sunday {
			t.Fatalf("weekend slot %s", s.Date)
		}
		if s.Date == "2026-05-26" {
			may26 = true
		}
	}
	if !may26 {
		t.Fatal("the business day after Memorial Day is missing")
	}
}

type slot struct {
	Start  string `json:"starts_at"`
	Date   string `json:"date"`
	Time   string `json:"time"`
	Format string `json:"format"`
	Video  bool   `json:"video_only_day"`
}

func (k *kit) slots(emergency bool) []slot {
	k.t.Helper()
	path := "/api/slots"
	if emergency {
		path += "?emergency=true"
	}
	var body struct {
		Slots []slot `json:"slots"`
	}
	k.decode(k.want(k.do(coretest.Staff, "GET", path, "", nil), http.StatusOK), &body)
	return body.Slots
}
