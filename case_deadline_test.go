package intake

import (
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func TestCaseDeadline(t *testing.T) {
	def := forms.Form{Tracks: []forms.Track{{Screens: []forms.Screen{{Fields: []forms.Field{
		{ID: "when", Type: forms.TypeDate}, {ID: "who", Type: forms.TypeRadio, Options: []forms.Option{{Value: "office", Label: "Sample Office"}, {Value: "panel", Label: "Sample Panel"}, {Value: "unsure", Label: "Not sure"}}},
	}}}}}}
	area := reviewArea{DeadlineDate: "when", DeadlineKind: "who", DeadlineRules: "Sample Office = 1 year\r\npanel=120 days\n"}
	for _, c := range []struct{ when, who, due string }{
		{"2026-03-10", "office", "2027-03-10"}, {"2024-02-29", "office", "2025-02-28"}, {"2026-03-10", "panel", "2026-07-08"},
		{"2026-03-10", "unsure", ""}, {"2026-03-10", "", ""}, {"", "office", ""}, {"soon", "office", ""},
	} {
		answers := forms.Answers{"when": {Value: c.when}, "who": {Value: c.who}}
		got := ""
		if due, ok := area.caseDue(def, answers); ok {
			got = due.Format(time.DateOnly)
		}
		if got != c.due {
			t.Errorf("%s %s: %q, want %q", c.when, c.who, got, c.due)
		}
	}
	plain := reviewArea{DeadlineDate: "when", DeadlineRules: "1 month"}
	if due, ok := plain.caseDue(def, forms.Answers{"when": {Value: "2026-01-31"}}); !ok || due.Format(time.DateOnly) != "2026-02-28" {
		t.Error("a month from January 31", due, ok)
	}
	if _, ok := plain.caseDue(def, forms.Answers{"when": {Unknown: true}}); ok {
		t.Error("worked out a deadline from a date they don't know")
	}
	for _, bad := range []string{"a year", "120", "Office: 1 year", "= 3 weeks"} {
		if _, err := parseDeadlineRules(bad); err == nil {
			t.Errorf("took %q", bad)
		}
	}
	today := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	bands := deadlineBands{Critical: 14, Urgent: 30, Soon: 90}
	for days, want := range map[int]string{-1: deadlinePassed, 0: deadlineCritical, 14: deadlineCritical, 15: deadlineUrgent, 30: deadlineUrgent, 31: deadlineSoon, 90: deadlineSoon, 91: deadlineInTime} {
		if got := bands.of(today.AddDate(0, 0, days), today); got != want {
			t.Errorf("%d days: %s, want %s", days, got, want)
		}
	}
}
