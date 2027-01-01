package intake

import (
	"reflect"
	"testing"
	"time"
)

func TestClosedDays(t *testing.T) {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	allDay := func(title, from, to string) coreEvent {
		a, err1 := time.ParseInLocation("2006-01-02", from, loc)
		b, err2 := time.ParseInLocation("2006-01-02", to, loc)
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
		return coreEvent{Title: title, AllDay: true, StartsAt: a.UTC().Format(time.RFC3339), EndsAt: b.UTC().Format(time.RFC3339)}
	}
	bare := func(ev coreEvent) coreEvent { ev.Title = ""; return ev }
	rules := bookRules{AllDayCloses: true, VideoTitle: "video only", OpenTitles: []string{" Birthday", ""}}
	video, birthday := allDay("Video only", "2027-01-11", "2027-01-12"), allDay("birthday ", "2027-01-13", "2027-01-14")
	named := allDay("Jordan: Video Only, all day", "2027-01-11", "2027-01-12")
	trial := allDay("Trial", "2027-01-11", "2027-01-12")
	// Across the March clock change, the trip is still three dates.
	trip := allDay("Trip", "2027-03-13", "2027-03-16")
	for _, c := range []struct {
		name               string
		visible, occupancy []coreEvent
		rules              bookRules
		want               map[string]bool
	}{
		{"open titles", []coreEvent{video, birthday}, []coreEvent{bare(video), bare(birthday)}, rules, map[string]bool{}},
		{"the video words inside a longer title", []coreEvent{named}, []coreEvent{bare(named)}, rules, map[string]bool{}},
		{"a second entry the same day", []coreEvent{video}, []coreEvent{bare(video), bare(trial)}, rules, map[string]bool{"2027-01-11": true}},
		{"no title to read", nil, []coreEvent{bare(trip)}, rules, map[string]bool{"2027-03-13": true, "2027-03-14": true, "2027-03-15": true}},
		{"off", []coreEvent{trial}, []coreEvent{bare(trial)}, bookRules{}, map[string]bool{}},
	} {
		if got := closedDays(c.visible, c.occupancy, c.rules, loc); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if !videoDay([]coreEvent{named}, "2027-01-11", rules.VideoTitle, loc) || videoDay([]coreEvent{named}, "2027-01-11", " ", loc) {
		t.Error("the video words anywhere in the title mark the day, and no words mark none")
	}
	long := allDay("Video only", "2027-01-11", "2027-01-14")
	if !videoDay([]coreEvent{long}, "2027-01-13", "Video only", loc) || videoDay([]coreEvent{long}, "2027-01-14", "Video only", loc) {
		t.Error("a video-only entry marks every day it covers, and no more")
	}
}
