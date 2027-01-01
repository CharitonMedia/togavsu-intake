package intake

import (
	"context"
	"encoding/base64"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"slices"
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
	held  bool
}

// visitorSlots serves a visitor moving from day to day from the times they were just shown.
// Booking always checks the calendar itself, so an old list can't double-book. The second
// answer says that today has an open time, and that it waits for the firm's approval.
func (s *Server) visitorSlots(ctx context.Context, emergency bool, format string, moving bool) ([]slot, bool, error) {
	key := format
	if emergency {
		key += " emergency"
	}
	if todayOpen(ctx) {
		key += " today"
	}
	s.public.mu.Lock()
	kept, ok := s.public.slots[key]
	s.public.mu.Unlock()
	if moving && ok && time.Since(kept.at) < durationMinutes(one) {
		return kept.slots, kept.held, nil
	}
	slots, err := s.openSlots(ctx, "", emergency, "", format)
	if err != nil {
		return nil, false, err
	}
	all := len(slots)
	slots = slices.DeleteFunc(slots, func(sl slot) bool { return sl.held })
	held := len(slots) < all
	apart, err := s.boolSetting(ctx, "times_back_to_back")
	if err != nil {
		return nil, false, err
	}
	if apart {
		slots = backToBack(slots)
	}
	s.public.mu.Lock()
	defer s.public.mu.Unlock()
	if s.public.slots == nil {
		s.public.slots = map[string]cachedSlots{}
	}
	s.public.slots[key] = cachedSlots{at: time.Now(), slots: slots, held: held}
	return slots, held, nil
}

// backToBack keeps the open times a visitor can choose between, one consult after another
// from where the calendar opens up. Any open time still books, so one that shifts while a
// visitor decides is not refused.
func backToBack(slots []slot) []slot {
	out := []slot{}
	var free time.Time
	for _, sl := range slots {
		at, err := time.Parse(time.RFC3339, sl.Start)
		if err != nil || at.Before(free) {
			continue
		}
		free = at.Add(durationMinutes(sl.Duration))
		out = append(out, sl)
	}
	return out
}

// firmColorMark is what publicFirm.Color holds in front of the six digits.
const firmColorMark = "--firm:#"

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
	if st, err := s.settings(ctx); err == nil {
		for _, color := range []string{st["client_page_color"], f.ClientPortal.Header} {
			if color = strings.TrimSpace(color); out.Color == "" && hexColor.MatchString(color) {
				out.Color = template.CSS("--firm:" + color)
			}
		}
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

// pageWords puts the firm's words on a client's page: its heading, what is under it, and
// the questions whose wording is the firm's.
func (s *Server) pageWords(ctx context.Context, data map[string]any, step string, firm publicFirm, fees consultFees, p leadPayload) {
	zone := firm.zone
	if zone == nil {
		zone = time.UTC
	}
	blanks := map[string]string{"firm": firstNonEmpty(firm.Name, "us"), "first": p.First, "zone": zoneWord(s.now().In(zone).Format("MST")), "fee": "", "emergency_fee": ""}
	if fees.Enabled {
		if cents, err := fees.amount(false); err == nil {
			blanks["fee"] = moneyShort(cents)
		}
		if cents, err := fees.amount(true); err == nil {
			blanks["emergency_fee"] = moneyShort(cents)
		}
	}
	words := s.clientWords(ctx, blanks)
	page := map[string]string{"orientation": "welcome", "triage": "about", "booking": "time", "payment": "pay", "questionnaire": "questions", "done": "done", "case": "case", "schedule": "schedule", "today": "today"}[step]
	if step == "payment" && !fees.Enabled {
		page = "confirm"
	}
	data["Legal"] = legalTexts(words, firm)
	if data["Received"] != nil {
		page = "waiting"
	}
	data["W"], data["Title"] = words, words[page+"_title"]
	if data["Intro"] == nil {
		data["Intro"] = paragraphs(words[page+"_text"])
	}
	if data["FormatName"] == "by video" {
		data["FormatName"] = "by " + videoWord(words)
	}
	if step == "orientation" {
		data["Tag"], data["Expect"] = words["welcome_tag"], expectSteps(words["expect"])
		if data["CaseOnly"] != nil {
			data["Title"], data["Intro"], data["Expect"] = words["case_welcome_title"], paragraphs(words["case_welcome_text"]), expectSteps(words["case_expect"])
		}
	}
}

// publicClosed tells a visitor that online booking is off, and how to reach the firm.
func (s *Server) publicClosed(w http.ResponseWriter, r *http.Request, status int) {
	data := map[string]any{"Title": "Let's talk", "Public": true}
	if s.c.DB == nil {
		data["Intro"] = []string{"We aren't booking online right now. Please call us."}
	} else {
		firm := s.publicFirmDetails(r.Context())
		data["Firm"], data["Intro"] = firm, paragraphs(s.clientWords(r.Context(), map[string]string{"firm": firm.Name})["closed_text"])
	}
	s.render(w, status, "public_off", data)
}

// paragraphs splits a firm's own text where it left an empty line.
func paragraphs(text string) []string {
	out := []string{}
	for _, p := range strings.Split(text, "\n\n") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// legalText is a policy the firm shows on the page, or the address of the one it links to.
type legalText struct {
	ID, Name, URL string
	Lines         []legalLine
}

type legalLine struct{ Heading, Item, Text string }

func legalTexts(words map[string]string, firm publicFirm) []legalText {
	var out []legalText
	for _, l := range []struct{ id, name, url, text string }{{"privacy", "Privacy Policy", firm.Privacy, words["privacy_text"]}, {"terms", "Terms of Service", firm.Terms, words["terms_text"]}} {
		doc := legalText{ID: l.id, Name: l.name, URL: l.url}
		if doc.URL == "" {
			for _, line := range strings.Split(l.text, "\n") {
				line = strings.TrimSpace(line)
				heading, isHeading := strings.CutPrefix(line, "## ")
				item, isItem := strings.CutPrefix(line, "- ")
				switch {
				case isHeading:
					doc.Lines = append(doc.Lines, legalLine{Heading: heading})
				case isItem:
					doc.Lines = append(doc.Lines, legalLine{Item: item})
				case line != "":
					doc.Lines = append(doc.Lines, legalLine{Text: line})
				}
			}
		}
		if doc.URL != "" || len(doc.Lines) > zero {
			out = append(out, doc)
		}
	}
	return out
}

// urgentCost says what meeting soon costs, beside the question that asks about it.
func urgentCost(fees consultFees) string {
	if !fees.Enabled {
		return ""
	}
	urgent, err := fees.amount(true)
	if err != nil {
		return ""
	}
	said := "An emergency consultation is " + moneyShort(urgent)
	if usual, err := fees.amount(false); err == nil {
		said += ", instead of our usual " + moneyShort(usual)
	}
	return said + "."
}

type publicStepMark struct {
	Name          string
	Done, Current bool
}

func publicSteps(step string, fees bool) []publicStepMark {
	names := []struct{ step, name string }{{"triage", "About you"}, {"booking", "Time"}, {"payment", "Confirm"}, {"questionnaire", "Questions"}}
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

// reviewSteps are the steps of a visitor whose case the firm reads first.
func reviewSteps(step string) []publicStepMark {
	sent := step != stepReview
	return []publicStepMark{{Name: "About you", Done: true}, {Name: "Your case", Done: sent, Current: !sent}, {Name: "We read it", Current: sent}}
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

// clientCSS is the look of every public page, fonts included, written into the page. A
// public page can't keep a file for the next one, and each file counts against the core's
// limit of requests a minute, so a page that brings everything lets more visitors through.
var clientCSS = sync.OnceValues(func() (template.CSS, error) {
	root, err := pagesRoot()
	if err != nil {
		return "", err
	}
	css, err := fs.ReadFile(root, "client.css")
	if err != nil {
		return "", err
	}
	text := string(css)
	for _, font := range []string{"serif.woff2", "sans.woff2"} {
		raw, err := fs.ReadFile(root, font)
		if err != nil {
			return "", err
		}
		text = strings.ReplaceAll(text, "url("+font+")", "url(data:font/woff2;base64,"+base64.StdEncoding.EncodeToString(raw)+")")
	}
	return template.CSS(text), nil
})
