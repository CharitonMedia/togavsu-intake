package intake

import (
	"testing"
	"time"
)

func TestTimePicker(t *testing.T) {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) slot {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return slot{Date: v.Format("2006-01-02"), Time: v.Format("15:04"), Start: v.Format(time.RFC3339)}
	}
	slots := []slot{at("2027-01-08 09:00"), at("2027-01-08 14:30"), at("2027-01-12 11:45"), at("2027-01-12 12:00")}
	link := func(day string) string { return "?day=" + day }
	p := newTimePicker(slots, loc, "", "", link)
	if len(p.Days) != 2 || !p.Days[0].Chosen || p.Days[1].Chosen || p.Days[1].Weekday != "Tue" || p.Days[1].Label != "Jan 12" || p.Days[1].URL != "?day=2027-01-12" {
		t.Fatal(p.Days)
	}
	if p.Day != "Friday, January 8" || p.Zone != "CST" || len(p.Morning) != 1 || p.Morning[0].Label != "9:00 AM" || !p.Morning[0].Chosen || len(p.Afternoon) != 1 || p.Afternoon[0].Label != "2:30 PM" || p.Afternoon[0].Chosen {
		t.Fatalf("%+v", p)
	}
	// Noon is afternoon, and a page drawn again keeps the day and time the visitor chose.
	p = newTimePicker(slots, loc, "", slots[3].Start, link)
	if p.Day != "Tuesday, January 12" || p.Morning[0].Chosen || p.Afternoon[0].Label != "12:00 PM" || !p.Afternoon[0].Chosen {
		t.Fatalf("%+v", p)
	}
	// A day with nothing open falls back to the first open day.
	if p = newTimePicker(slots, loc, "2027-01-09", "", link); p.Day != "Friday, January 8" {
		t.Fatal(p.Day)
	}
	if p = newTimePicker(nil, loc, "", "", link); len(p.Days) != 0 {
		t.Fatal(p)
	}
}

func TestWebAddress(t *testing.T) {
	for raw, want := range map[string]string{"https://example.test/terms": "https://example.test/terms", " https://example.test ": "https://example.test", "http://example.test": "", "javascript:alert(1)": "", "example.test": "", "": ""} {
		if got := webAddress(raw); got != want {
			t.Errorf("%q: %q", raw, got)
		}
	}
}
