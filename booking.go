package intake

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Booking rules are module settings. Slots are civil times in the firm's zone, so a
// daylight-saving change does not shift a 9:00 consult to 8:00 or 10:00. Weekends and
// US federal holidays are closed. An all-day calendar entry whose title matches
// video_day_title marks a video-only day. With all_day_closes on, every other all-day
// entry closes its day.

var bookingEventKey = ctxKey(two)

type slot struct {
	Date     string   `json:"date"`
	Time     string   `json:"time"`
	Start    string   `json:"starts_at"`
	Duration int      `json:"duration_minutes"`
	Format   string   `json:"format"`
	Formats  []string `json:"formats,omitempty"`
	VideoDay bool     `json:"video_only_day"`
	// held marks a time today that waits for the firm's approval. It is never offered.
	held bool
}

type bookRules struct {
	StandardFirst    int
	StandardWindow   int
	StandardDuration int
	EmergencyWindow  int
	EmergencyDur     int
	Grid             int
	VideoTitle       string
	StartHour        int
	EndHour          int
	EmergencyNotice  int
	AllDayCloses     bool
	SameDayApproval  bool
	OpenTitles       []string
}

func (s *Server) rules(ctx context.Context) (bookRules, error) {
	var r bookRules
	var err error
	if r.StandardFirst, err = s.intSetting(ctx, "standard_first_business_day"); err != nil {
		return r, err
	}
	if r.StandardWindow, err = s.intSetting(ctx, "standard_window_days"); err != nil {
		return r, err
	}
	if r.StandardDuration, err = s.intSetting(ctx, "standard_duration_minutes"); err != nil {
		return r, err
	}
	if r.EmergencyWindow, err = s.intSetting(ctx, "emergency_window_days"); err != nil {
		return r, err
	}
	if r.EmergencyDur, err = s.intSetting(ctx, "emergency_duration_minutes"); err != nil {
		return r, err
	}
	if r.Grid, err = s.intSetting(ctx, "slot_grid_minutes"); err != nil {
		return r, err
	}
	st, err := s.settings(ctx)
	if err != nil {
		return r, err
	}
	r.VideoTitle = st["video_day_title"]
	if r.StartHour, err = s.intSetting(ctx, "workday_start_hour"); err != nil {
		return r, err
	}
	if r.EndHour, err = s.intSetting(ctx, "workday_end_hour"); err != nil {
		return r, err
	}
	if r.EmergencyNotice, err = s.intSetting(ctx, "emergency_notice_hours"); err != nil {
		return r, err
	}
	if r.AllDayCloses, err = s.boolSetting(ctx, "all_day_closes"); err != nil {
		return r, err
	}
	if r.SameDayApproval, err = s.boolSetting(ctx, "same_day_approval"); err != nil {
		return r, err
	}
	for _, title := range strings.Split(st["all_day_open_titles"], ",") {
		r.OpenTitles = append(r.OpenTitles, title)
	}
	if r.EmergencyNotice < zero {
		return r, unprocessable("Set the emergency notice to 0 hours or more in Intake settings.", nil)
	}
	if r.StartHour < zero || r.EndHour > hoursPerDay || r.StartHour >= r.EndHour || r.StandardDuration < one || r.EmergencyDur < one {
		return r, unprocessable("Set valid consultation hours and appointment lengths in Intake settings.", nil)
	}
	return r, nil
}

func (s *Server) slotsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	q := r.URL.Query()
	emergency := q.Get("kind") == "emergency" || q.Get("emergency") == "true" || q.Get("emergency") == "1"
	slots, err := s.offerSlots(r.Context(), v.Token, emergency, q.Get("attorney_user_id"), q.Get("format"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	loc := s.location(r.Context(), v.Token)
	writeJSON(w, http.StatusOK, map[string]any{"time_zone": loc.String(), "slots": slots})
}

func (s *Server) offerSlots(ctx context.Context, tok string, emergency bool, attorneyID, format string, ignoreHolds ...bool) ([]slot, error) {
	slots, err := s.openSlots(ctx, tok, emergency, attorneyID, format, ignoreHolds...)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slots, func(sl slot) bool { return sl.held }), nil
}

// openSlots is every open time, those today that wait for the firm's approval included.
func (s *Server) openSlots(ctx context.Context, tok string, emergency bool, attorneyID, format string, ignoreHolds ...bool) ([]slot, error) {
	// Only video availability belongs to one attorney. Client-supplied ids on
	// other formats must not hide another active user's appointments.
	if format != "video" {
		attorneyID = ""
	} else if attorneyID != "" {
		if _, _, err := s.bookingChoice(ctx, tok, "", format, attorneyID); err != nil {
			return nil, err
		}
	}
	rules, err := s.rules(ctx)
	if err != nil {
		return nil, err
	}
	if rules.Grid < one {
		return nil, unprocessable("Set the appointment time spacing in Intake settings.", nil)
	}
	loc := s.location(ctx, tok)
	now := s.now().In(loc)
	// Staff taking a call may book an emergency as soon as the calendar allows.
	soonest := now
	if tok == "" {
		soonest = now.Add(durationMinutes(rules.EmergencyNotice * sixty))
	}
	holdToday := tok == "" && rules.SameDayApproval && !todayOpen(ctx)
	startDay, endDay := s.window(now, rules, emergency)
	from := time.Date(startDay.Year(), startDay.Month(), startDay.Day(), zero, zero, zero, zero, loc)
	to := time.Date(endDay.Year(), endDay.Month(), endDay.Day(), rules.EndHour, zero, zero, zero, loc)
	// Busy times come first: the core reads connected outside calendars again for them, or
	// refuses, and then no times are offered. The titles read next are then as new.
	busy, err := s.calendarBusy(ctx, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	events, err := s.listCalendarEvents(withoutPublicStep(ctx), "", from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	// Only the continuation's own timed event needs an occupancy marker.
	// Core 2i identifies all-day intervals directly, titles or not.
	markers := map[string]int{}
	ownID, _ := ctx.Value(bookingEventKey).(string)
	visible := make([]coreEvent, zero, len(events))
	for _, event := range events {
		if ownID != "" && event.ID == ownID {
			// Occupancy exposes intervals only. Remove exactly this event's interval;
			// another event with the same bounds must continue to block the slot.
			markers[event.StartsAt+"/"+event.EndsAt]++
			continue
		}
		visible = append(visible, event)
	}
	events = visible
	closed := closedDays(visible, busy, rules, loc)
	for _, interval := range busy {
		key := interval.StartsAt + "/" + interval.EndsAt
		if !interval.AllDay && markers[key] > zero {
			markers[key]--
			continue
		}
		events = append(events, interval)
	}
	// Slot lists exclude live holds. A booking recheck ignores holds only after
	// holdCheckedSlot has acquired this workflow's reservation.
	if len(ignoreHolds) == zero {
		rows, err := s.c.DB.QueryContext(ctx, `SELECT starts_at,ends_at FROM slot_holds WHERE expires_at>$1`, s.now())
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var start, end time.Time
			if err := rows.Scan(&start, &end); err != nil {
				rows.Close()
				return nil, err
			}
			events = append(events, coreEvent{StartsAt: start.Format(time.RFC3339), EndsAt: end.Format(time.RFC3339)})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	var freeDates map[string]bool
	if attorneyID != "" {
		dates, err := s.previewDates(ctx, tok, map[string]any{
			"user_id": attorneyID, "start_date": startDay.Format("2006-01-02"), "end_date": endDay.Format("2006-01-02"),
		})
		if err == nil {
			freeDates = map[string]bool{}
			for _, d := range dates {
				freeDates[d] = true
			}
		}
	}
	var out []slot
	for day := startDay; !day.After(endDay); day = day.AddDate(zero, zero, one) {
		if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday || federalHoliday(day) {
			continue
		}
		key := day.Format("2006-01-02")
		if freeDates != nil && !freeDates[key] || closed[key] {
			continue
		}
		videoOnly := videoDay(events, key, rules.VideoTitle, loc)
		if videoOnly && format != "" && format != "video" {
			continue
		}
		for mins := rules.StartHour * sixty; mins+slotDur(rules, emergency) <= rules.EndHour*sixty; mins += rules.Grid {
			at := time.Date(day.Year(), day.Month(), day.Day(), mins/sixty, mins%sixty, zero, zero, loc)
			// The firm decides about today itself, so its own hours of notice don't.
			today := rules.SameDayApproval && sameDay(day, now)
			if emergency && (today && at.Before(now) || !today && at.Before(soonest)) {
				continue
			}
			if !emergency && businessDaysBetween(now, day) < rules.StandardFirst {
				continue
			}
			end := at.Add(durationMinutes(slotDur(rules, emergency)))
			if overlaps(events, at, end, loc) {
				continue
			}
			formats := []string{"in_person", "telephone", "video"}
			primary := "in_person"
			if videoOnly {
				formats = []string{"video"}
				primary = "video"
			}
			if format != "" {
				formats = []string{format}
				primary = format
			}
			out = append(out, slot{
				Date: key, Time: at.Format("15:04"), Start: at.Format(time.RFC3339),
				Duration: slotDur(rules, emergency), Format: primary, Formats: formats, VideoDay: videoOnly, held: today && holdToday,
			})
		}
	}
	if out == nil {
		out = []slot{}
	}
	return out, nil
}

func formatListed(formats []string, want string) bool {
	if want == "" {
		return true
	}
	for _, f := range formats {
		if f == want {
			return true
		}
	}
	return false
}

func slotDur(r bookRules, emergency bool) int {
	if emergency {
		return r.EmergencyDur
	}
	return r.StandardDuration
}

func (s *Server) window(now time.Time, r bookRules, emergency bool) (time.Time, time.Time) {
	start := time.Date(now.Year(), now.Month(), now.Day(), zero, zero, zero, zero, now.Location())
	if emergency {
		return start, start.AddDate(zero, zero, r.EmergencyWindow)
	}
	return start, start.AddDate(zero, zero, r.StandardWindow)
}

func businessDaysBetween(now, day time.Time) int {
	a := time.Date(now.Year(), now.Month(), now.Day(), zero, zero, zero, zero, now.Location())
	b := time.Date(day.Year(), day.Month(), day.Day(), zero, zero, zero, zero, day.Location())
	n := zero
	for a.Before(b) {
		a = a.AddDate(zero, zero, one)
		if a.Weekday() != time.Saturday && a.Weekday() != time.Sunday && !federalHoliday(a) {
			n++
		}
	}
	return n
}

func videoDay(events []coreEvent, day, title string, loc *time.Location) bool {
	title = strings.TrimSpace(title)
	if title == "" {
		return false
	}
	for _, ev := range events {
		if !ev.AllDay || !titleNames(ev.Title, title) {
			continue
		}
		for _, covered := range eventDays(ev, loc) {
			if covered == day {
				return true
			}
		}
	}
	return false
}

// eventDays lists the firm's dates an all-day entry covers. It ends at midnight, so the
// date it ends on isn't one of them.
func eventDays(ev coreEvent, loc *time.Location) []string {
	start, err := time.Parse(time.RFC3339, ev.StartsAt)
	if err != nil {
		return []string{civilKey(ev.StartsAt, loc)}
	}
	start = start.In(loc)
	days := []string{start.Format("2006-01-02")}
	end, err := time.Parse(time.RFC3339, ev.EndsAt)
	if err != nil {
		return days
	}
	day := time.Date(start.Year(), start.Month(), start.Day(), zero, zero, zero, zero, loc)
	for day = day.AddDate(zero, zero, one); day.Before(end); day = day.AddDate(zero, zero, one) {
		days = append(days, day.Format("2006-01-02"))
	}
	return days
}

// closedDays are the dates an all-day entry closes. Intake sees some entries with their
// titles and the rest as bare intervals. An interval is an open entry's own only as many
// times as that entry is there, so a second entry on the same dates still closes them.
func closedDays(visible, occupancy []coreEvent, rules bookRules, loc *time.Location) map[string]bool {
	out := map[string]bool{}
	if !rules.AllDayCloses {
		return out
	}
	open := map[string]int{}
	for _, ev := range visible {
		if ev.AllDay && (titleNames(ev.Title, rules.VideoTitle) || titleListed(rules.OpenTitles, ev.Title)) {
			open[ev.StartsAt+"/"+ev.EndsAt]++
		}
	}
	for _, ev := range occupancy {
		if !ev.AllDay {
			continue
		}
		if key := ev.StartsAt + "/" + ev.EndsAt; open[key] > zero {
			open[key]--
			continue
		}
		for _, day := range eventDays(ev, loc) {
			out[day] = true
		}
	}
	return out
}

// titleNames reports whether an entry's title has the video-day words in it, so "Pat
// available for Zoom" marks the day as plainly as the words alone.
func titleNames(title, words string) bool {
	words = strings.TrimSpace(words)
	return words != "" && strings.Contains(strings.ToLower(title), strings.ToLower(words))
}

func titleListed(titles []string, title string) bool {
	title = strings.TrimSpace(title)
	for _, listed := range titles {
		if listed = strings.TrimSpace(listed); listed != "" && strings.EqualFold(listed, title) {
			return true
		}
	}
	return false
}

func overlaps(events []coreEvent, start, end time.Time, loc *time.Location) bool {
	for _, ev := range events {
		if ev.AllDay {
			continue
		}
		es, err1 := time.Parse(time.RFC3339, ev.StartsAt)
		ee, err2 := time.Parse(time.RFC3339, ev.EndsAt)
		if err1 != nil || err2 != nil {
			continue
		}
		es, ee = es.In(loc), ee.In(loc)
		if start.Before(ee) && end.After(es) {
			return true
		}
	}
	return false
}

func civilKey(rfc string, loc *time.Location) string {
	t, err := time.Parse(time.RFC3339, rfc)
	if err != nil {
		if len(rfc) >= ten {
			return rfc[:ten]
		}
		return rfc
	}
	return t.In(loc).Format("2006-01-02")
}

func (s *Server) slotInstant(ctx context.Context, tok, date, clock string, emergency bool) (time.Time, int, error) {
	rules, err := s.rules(ctx)
	if err != nil {
		return time.Time{}, zero, err
	}
	loc := s.location(ctx, tok)
	at, err := time.ParseInLocation("2006-01-02 15:04", date+" "+clock, loc)
	if err != nil {
		return time.Time{}, zero, unprocessable("Choose a valid appointment date and time.", nil)
	}
	return at, slotDur(rules, emergency), nil
}

func (s *Server) slotAllowed(ctx context.Context, tok, date, clock, format string, emergency bool, attorney string) error {
	if tok == "" && !todayOpen(ctx) {
		rules, err := s.rules(ctx)
		if err != nil {
			return err
		}
		if rules.SameDayApproval {
			// Without the firm's zone nobody can say which day is today.
			if _, err := s.firmZone(ctx, tok); err != nil {
				return err
			}
			if date == firmDay(s.now(), s.location(ctx, tok)) {
				return conflictErr("same_day_approval", sameDayRefused, nil)
			}
		}
	}
	slots, err := s.offerSlots(ctx, tok, emergency, attorney, format, true)
	if err != nil {
		return err
	}
	for _, sl := range slots {
		if sl.Date == date && sl.Time == clock && (format == "" || formatListed(sl.Formats, format)) {
			return nil
		}
	}
	return conflictErr("slot_unavailable", "That time is no longer available. Choose another time.", nil)
}

// federalHoliday reports US federal holidays, including a Saturday holiday observed
// on Friday and a Sunday holiday observed on Monday.
func federalHoliday(day time.Time) bool {
	y := day.Year()
	fixed := []time.Time{
		observed(time.Date(y, time.January, one, zero, zero, zero, zero, day.Location())),
		observed(time.Date(y, time.June, hoursPerDay-five, zero, zero, zero, zero, day.Location())),
		observed(time.Date(y, time.July, four, zero, zero, zero, zero, day.Location())),
		observed(time.Date(y, time.November, ten+one, zero, zero, zero, zero, day.Location())),
		observed(time.Date(y, time.December, christmasDay, zero, zero, zero, zero, day.Location())),
	}
	for _, h := range fixed {
		if sameDay(h, day) {
			return true
		}
	}
	floating := []time.Time{
		nthWeekday(y, time.January, time.Monday, three, day.Location()),
		nthWeekday(y, time.February, time.Monday, three, day.Location()),
		lastWeekday(y, time.May, time.Monday, day.Location()),
		nthWeekday(y, time.September, time.Monday, one, day.Location()),
		nthWeekday(y, time.October, time.Monday, two, day.Location()),
		nthWeekday(y, time.November, time.Thursday, four, day.Location()),
	}
	for _, h := range floating {
		if sameDay(h, day) {
			return true
		}
	}
	return false
}

func observed(day time.Time) time.Time {
	switch day.Weekday() {
	case time.Saturday:
		return day.AddDate(zero, zero, -one)
	case time.Sunday:
		return day.AddDate(zero, zero, one)
	default:
		return day
	}
}

func nthWeekday(year int, month time.Month, weekday time.Weekday, n int, loc *time.Location) time.Time {
	t := time.Date(year, month, one, zero, zero, zero, zero, loc)
	seen := zero
	for t.Month() == month {
		if t.Weekday() == weekday {
			seen++
			if seen == n {
				return t
			}
		}
		t = t.AddDate(zero, zero, one)
	}
	return time.Time{}
}

func lastWeekday(year int, month time.Month, weekday time.Weekday, loc *time.Location) time.Time {
	t := time.Date(year, month, one, zero, zero, zero, zero, loc).AddDate(zero, one, -one)
	for t.Weekday() != weekday {
		t = t.AddDate(zero, zero, -one)
	}
	return t
}

func sameDay(a, b time.Time) bool {
	return a.Year() == b.Year() && a.Month() == b.Month() && a.Day() == b.Day()
}
