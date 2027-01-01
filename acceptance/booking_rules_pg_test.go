package acceptance

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

// All-day entries close their day once the firm turns that on, apart from the titles it lists.
func TestAllDayEntriesCloseTheDay(t *testing.T) {
	k := installedAt(t, time.Date(2026, 3, 6, 16, 0, 0, 0, time.UTC))
	k.firm()
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, chicago()) }
	add := func(title string, from, to int) {
		k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
			"title": title, "kind": "other", "all_day": true,
			"starts_at": day(from).Format(time.RFC3339), "ends_at": day(to).Format(time.RFC3339),
		})
	}
	add("Trial", 16, 18)
	add("Video only", 19, 20)
	add("Office birthday", 20, 21)
	open := func() map[string]bool {
		out := map[string]bool{}
		for _, sl := range k.slots(false) {
			out[sl.Date] = true
		}
		return out
	}
	if got := open(); !got["2026-03-16"] || !got["2026-03-17"] {
		t.Fatal("closed with the setting off", got)
	}
	k.setSetting("all_day_closes", "true")
	if got := open(); got["2026-03-16"] || got["2026-03-17"] || !got["2026-03-18"] || !got["2026-03-19"] || got["2026-03-20"] {
		t.Fatal(got)
	}
	k.setSetting("all_day_open_titles", "Garbage day, office birthday")
	if got := open(); got["2026-03-16"] || !got["2026-03-20"] {
		t.Fatal(got)
	}
}

// The firm's notice holds for a client booking an emergency online, not for staff on the phone.
func TestEmergencyNotice(t *testing.T) {
	// Monday, 10 AM in Chicago.
	now := time.Date(2026, 3, 9, 15, 0, 0, 0, time.UTC)
	k := installedAt(t, now)
	k.firm()
	k.enablePublic()
	k.setSetting("emergency_notice_hours", "4")
	if first := mustTime(k.slots(true)[0].Start); first.Sub(now) >= 4*time.Hour {
		t.Fatal("staff were held to the online notice", first)
	}
	p := k.public("SyntheticNotice/2026")
	p.start()
	var body struct {
		Slots []slot `json:"slots"`
	}
	k.decode(k.want(p.do("GET", "/p/intake/api/public/slots?emergency=true&step_token="+url.QueryEscape(p.tok), nil), http.StatusOK), &body)
	if first := mustTime(body.Slots[0].Start); first.Sub(now) != 4*time.Hour {
		t.Fatal("first online emergency time", first)
	}
}
