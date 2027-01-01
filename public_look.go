package intake

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// publicFirm is the firm as a website visitor sees it on every public page. The name,
// contact details and header color are the firm's own, from the core.
type publicFirm struct {
	Name, Address, Phone, Email string
	Color                       template.CSS
	Terms, Privacy              string
	zone                        *time.Location
}

// publicCache keeps what public pages would otherwise read again on every click: the core
// allows a module 120 reads of the firm profile and of the calendar a minute, for all
// visitors together.
type publicCache struct {
	mu     sync.Mutex
	firmAt time.Time
	firm   publicFirm
	slots  map[string]cachedSlots
}

type cachedSlots struct {
	at    time.Time
	slots []slot
}

// visitorSlots serves a visitor moving from day to day from the times they were just shown.
// Booking always checks the calendar itself, so an old list can't double-book.
func (s *Server) visitorSlots(ctx context.Context, emergency bool, format string, moving bool) ([]slot, error) {
	key := format
	if emergency {
		key += " emergency"
	}
	s.public.mu.Lock()
	kept, ok := s.public.slots[key]
	s.public.mu.Unlock()
	if moving && ok && time.Since(kept.at) < durationMinutes(one) {
		return kept.slots, nil
	}
	slots, err := s.offerSlots(ctx, "", emergency, "", format)
	if err != nil {
		return nil, err
	}
	s.public.mu.Lock()
	defer s.public.mu.Unlock()
	if s.public.slots == nil {
		s.public.slots = map[string]cachedSlots{}
	}
	s.public.slots[key] = cachedSlots{at: time.Now(), slots: slots}
	return slots, nil
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// publicFirmDetails never stops a page: a firm profile that can't be read leaves a plain
// header, and a link that isn't a web address is left out.
// The firm's own preview always reads afresh, so a change shows at once.
func (s *Server) publicFirmDetails(ctx context.Context) publicFirm {
	s.public.mu.Lock()
	defer s.public.mu.Unlock()
	if previewNonce(ctx) == "" && !s.public.firmAt.IsZero() && time.Since(s.public.firmAt) < durationMinutes(one) {
		return s.public.firm
	}
	var f firmProfile
	err := s.call(withoutPublicStep(ctx), http.MethodGet, "/api/v1/firm-profile", "", nil, &f)
	if err != nil {
		s.c.Log.Print("intake: the public pages could not read the firm profile")
	}
	out := publicFirm{Name: f.Name, Address: f.Address, Phone: f.Phone, Email: f.Email, zone: time.UTC}
	if zone, err := time.LoadLocation(strings.TrimSpace(f.TimeZone)); err == nil && f.TimeZone != "" {
		out.zone = zone
	}
	if hexColor.MatchString(f.ClientPortal.Header) {
		out.Color = template.CSS("--firm:" + f.ClientPortal.Header)
	}
	if st, err := s.settings(ctx); err == nil {
		out.Terms, out.Privacy = webAddress(st["terms_url"]), webAddress(st["privacy_url"])
	}
	if err == nil {
		s.public.firm, s.public.firmAt = out, time.Now()
	}
	return out
}

func webAddress(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return u.String()
}

// The names of the public steps, in the order a visitor meets them.
var publicTitles = map[string]string{
	"orientation":   "Request a consultation",
	"triage":        "Tell us about your matter",
	"booking":       "Choose a time",
	"payment":       "Pay and confirm",
	"questionnaire": "A few questions",
}

type publicStepMark struct {
	Name          string
	Done, Current bool
}

func publicSteps(step string, fees bool) []publicStepMark {
	names := []struct{ step, name string }{{"triage", "Your details"}, {"booking", "Time"}, {"payment", "Payment"}, {"questionnaire", "Questions"}}
	out, before := []publicStepMark{}, true
	for _, n := range names {
		if n.step == "payment" && !fees {
			continue
		}
		current := n.step == step
		if current {
			before = false
		}
		out = append(out, publicStepMark{Name: n.name, Done: before, Current: current})
	}
	if before {
		return nil
	}
	return out
}

// consultChoice describes one kind of consultation the way a visitor compares them.
type consultChoice struct {
	Name, Price, When string
	Minutes           int
	Emergency         bool
}

func (s *Server) consultChoices(ctx context.Context, zone *time.Location, fees consultFees) ([]consultChoice, error) {
	rules, err := s.rules(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now().In(zone)
	first := now
	for businessDaysBetween(now, first) < rules.StandardFirst {
		first = first.AddDate(zero, zero, one)
	}
	price := func(emergency bool) string {
		if !fees.Enabled {
			return ""
		}
		cents, err := fees.amount(emergency)
		if err != nil {
			return ""
		}
		return moneyShort(cents)
	}
	return []consultChoice{
		{Name: "Standard consultation", Price: price(false), When: "From " + first.Format("Monday, January 2"), Minutes: rules.StandardDuration},
		{Name: "Emergency consultation", Price: price(true), When: "Within " + strconvI(rules.EmergencyWindow) + " days", Minutes: rules.EmergencyDur, Emergency: true},
	}, nil
}

// moneyShort drops the cents from a whole-dollar price.
func moneyShort(cents int) string { return strings.TrimSuffix(money(cents), ".00") }

type pickTime struct {
	Start, Label string
	Chosen       bool
}

type pickDay struct {
	Date, Weekday, Label, URL string
	Chosen                    bool
}

// timePicker is the open times as a visitor picks them: a day, then a time that day.
type timePicker struct {
	Days               []pickDay
	Day, Zone          string
	Morning, Afternoon []pickTime
}

func newTimePicker(slots []slot, loc *time.Location, day, chosen string, link func(day string) string) timePicker {
	var out timePicker
	if chosen != "" {
		day = civilKey(chosen, loc)
	}
	listed := false
	for _, sl := range slots {
		listed = listed || sl.Date == day
	}
	if !listed && len(slots) > zero {
		day = slots[zero].Date
	}
	picked := false
	for _, sl := range slots {
		picked = picked || sl.Start == chosen
	}
	last := ""
	for _, sl := range slots {
		at, err := time.Parse(time.RFC3339, sl.Start)
		if err != nil {
			continue
		}
		at = at.In(loc)
		if sl.Date != last {
			last = sl.Date
			out.Days = append(out.Days, pickDay{Date: sl.Date, Weekday: at.Format("Mon"), Label: at.Format("Jan 2"), URL: link(sl.Date), Chosen: sl.Date == day})
		}
		if sl.Date != day {
			continue
		}
		t := pickTime{Start: sl.Start, Label: at.Format("3:04 PM"), Chosen: sl.Start == chosen || !picked && len(out.Morning)+len(out.Afternoon) == zero}
		out.Day, out.Zone = at.Format("Monday, January 2"), at.Format("MST")
		if at.Hour() < twelveNoon {
			out.Morning = append(out.Morning, t)
		} else {
			out.Afternoon = append(out.Afternoon, t)
		}
	}
	return out
}

// showPhone writes a US number the way people read one.
func showPhone(raw string) string {
	e164, err := normalizePhone(raw, "1")
	national := strings.TrimPrefix(e164, "+1")
	if err != nil || len(national) != ten {
		return raw
	}
	return national[:three] + "-" + national[three:six] + "-" + national[six:]
}
