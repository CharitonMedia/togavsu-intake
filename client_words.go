package intake

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// Everything a client reads is the firm's voice. Each text here is one the firm can write
// itself on Intake settings; until it does, clients read Intake's.

type clientWord struct {
	Key     string `json:"key"`
	Page    string `json:"page"`
	Label   string `json:"label"`
	Default string `json:"default"`
	Words   string `json:"words"`
	Long    bool   `json:"long"`
}

var clientWordList = []clientWord{
	{Key: "welcome_tag", Page: "Welcome", Label: "Short line above the heading, such as Serving families across Missouri"},
	{Key: "welcome_title", Page: "Welcome", Label: "Heading", Default: "Schedule a consultation with {firm}"},
	{Key: "welcome_text", Page: "Welcome", Label: "Under the heading", Long: true, Default: "We're glad you're here. Tell us a little about what's going on, pick a time that works for you, and we'll take it from there."},
	{Key: "expect", Page: "Welcome", Label: "What to expect, one step on each line", Long: true, Default: "Tell us about yourself. Your name, how to reach you, and what you need help with.\nPick a time. Choose a day and time that work for you.\nPay the consultation fee. {fee}, collected before we set your appointment.\nAnswer a few questions. They help us get ready for you.\nWe meet. We go over everything and build a plan together."},
	{Key: "about_title", Page: "About them", Label: "Heading", Default: "Tell us about yourself"},
	{Key: "about_text", Page: "About them", Label: "Under the heading", Long: true, Default: "This only takes a few minutes, and it helps us get ready to help you."},
	{Key: "again_link", Page: "When a client books another visit", Label: "The link in the client portal", Default: "Need help with something else? Book another visit"},
	{Key: "again_text", Page: "When a client books another visit", Label: "Above the boxes we filled in", Long: true, Default: "Welcome back. We've filled in what we already have for you. Please change anything that's out of date."},
	{Key: "situation", Page: "About them", Label: "The question about what happened", Default: "In a sentence or two, what brings you in?"},
	{Key: "urgent", Page: "About them", Label: "The question about meeting soon. The cost is added for you", Default: "Do you need to meet within the next few days?"},
	{Key: "others", Page: "About them", Label: "Why you ask who else is involved", Long: true, Default: "We check for conflicts before we meet. Telling us a name doesn't contact that person or create any relationship with them."},
	{Key: "party", Page: "About them", Label: "Above the boxes about the other party, for the help that asks for them", Long: true, Default: "We ask who the other person is so we can check for conflicts before we meet. It doesn't contact them or create any relationship with them."},
	{Key: "consent", Page: "About them", Label: "Beside the consent box. Links to your terms and privacy policy are added for you", Long: true, Default: "I understand that submitting this form does not create an attorney-client relationship. I consent to electronic communication."},
	{Key: "privacy_text", Page: "About them", Label: "Your privacy policy, if you'd rather show it here than link to it. Start a heading with ## and a list line with -", Long: true},
	{Key: "terms_text", Page: "About them", Label: "Your terms of service, the same way", Long: true},
	{Key: "time_title", Page: "Time", Label: "Heading", Default: "Pick a time"},
	{Key: "time_text", Page: "Time", Label: "Under the heading", Long: true, Default: "Choose whatever works best for you. All times are {zone} time."},
	{Key: "today_ask", Page: "When someone needs to meet today", Label: "Shown when they need to meet soon, if same-day visits need your approval", Long: true, Default: "Do you need to see us today? We look at every same-day visit ourselves first. Call us, or send us your request and we'll get back to you as soon as we can. You pay nothing unless we say yes."},
	{Key: "today_asked", Page: "When someone needs to meet today", Label: "Once they asked", Long: true, Default: "We have your request to meet today, and we'll get back to you as soon as we've looked at our day. If it can't wait, please call us. You can also pick another day here."},
	{Key: "today_mail", Page: "When someone needs to meet today", Label: "The email when you approve, above the link", Long: true, Default: "We've looked at our day, and we can see you today. Use this link to pick a time and confirm it:"},
	{Key: "today_title", Page: "When someone needs to meet today", Label: "Heading where the link leads", Default: "We can see you today"},
	{Key: "today_text", Page: "When someone needs to meet today", Label: "Under that heading", Long: true, Default: "Pick the time that works for you and confirm it. This link works until the end of today."},
	{Key: "video_name", Page: "Time", Label: "What you call a video meeting, such as Zoom", Default: "Video"},
	{Key: "pay_title", Page: "Confirm", Label: "Heading", Default: "Confirm & pay"},
	{Key: "pay_text", Page: "Confirm", Label: "Under the heading", Long: true, Default: "Your consultation fee is collected before your appointment is set."},
	{Key: "confirm_title", Page: "Confirm", Label: "Heading when there is no fee", Default: "Does this look right?"},
	{Key: "confirm_text", Page: "Confirm", Label: "Under the heading when there is no fee", Long: true, Default: "Confirm your time and we'll put you on our calendar."},
	{Key: "fee_note", Page: "Confirm", Label: "Beside the price, such as Non-refundable consultation fee", Default: "Consultation fee"},
	{Key: "pick_title", Page: "Questions", Label: "Above the choices before the questions, when you offer any", Default: "Before we begin"},
	{Key: "pick_text", Page: "Questions", Label: "Under that heading", Long: true, Default: "Tell us what you need help with, so we can ask the right questions. You can choose more than one."},
	{Key: "questions_title", Page: "Questions", Label: "Heading", Default: "You're on our calendar, {first}"},
	{Key: "questions_text", Page: "Questions", Label: "Under the heading", Long: true, Default: "Your appointment is confirmed, and we look forward to meeting you. These questions help us get ready, so our time together goes to you. Answer what you can. It's fine not to know something."},
	{Key: "documents_text", Page: "Questions", Label: "What to do with documents, when the questions ask for some", Long: true, Default: "Have documents for us? Bring them when we meet, or call us and we'll help you send them."},
	{Key: "done_title", Page: "Finished", Label: "Heading", Default: "You're all set, {first}"},
	{Key: "done_text", Page: "Finished", Label: "Under the heading", Long: true, Default: "Thank you. Your answers have been submitted. We'll read them before we meet, and if anything changes or you think of something else, just call us."},
	{Key: "case_welcome_title", Page: "When you read the case first", Label: "Heading, when your website links straight to help you left off the booking page", Default: "Tell {firm} about your case"},
	{Key: "case_welcome_text", Page: "When you read the case first", Label: "Under that heading", Long: true, Default: "Start here. There is no charge for this, or for the consultation."},
	{Key: "case_expect", Page: "When you read the case first", Label: "What to expect there, one step on each line", Long: true, Default: "Tell us about your case. We ask what we need to know to see if we can help.\nWe read it. Someone here reads every case.\nYou hear from us. If we can help, we email you a link to pick a time.\nWe meet. The consultation is free."},
	{Key: "case_title", Page: "When you read the case first", Label: "Heading above the questions. What is under it is set for each practice area on Intake forms", Default: "Tell us what's been happening, {first}"},
	{Key: "waiting_title", Page: "When you read the case first", Label: "Heading once the case is sent", Default: "We have your case, {first}"},
	{Key: "schedule_title", Page: "When you read the case first", Label: "Heading where they pick a time after you accept", Default: "Let's find a time to talk, {first}"},
	{Key: "schedule_text", Page: "When you read the case first", Label: "Under that heading", Long: true, Default: "We've read your case and we'd like to talk with you about it. There is no charge for the consultation."},
	{Key: "closed_text", Page: "When online booking is off", Label: "What people read", Long: true, Default: "We aren't booking online right now, but we'd still like to hear from you. Please call us and we'll find a time together."},
	{Key: "mail_opening", Page: "Confirmation email", Label: "Opening", Long: true, Default: "Thank you for reaching out. Your consultation is set, and we look forward to meeting you."},
	{Key: "mail_closing", Page: "Confirmation email", Label: "Closing", Long: true, Default: "If you have a question or need a different time, please call us."},
}

func (s *Server) savedClientWords(ctx context.Context) (map[string]string, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT word_key,words FROM client_words`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	saved := map[string]string{}
	for rows.Next() {
		var key, words string
		if err := rows.Scan(&key, &words); err != nil {
			return nil, err
		}
		saved[key] = words
	}
	return saved, rows.Err()
}

// clientWords is every text with its blanks filled. A firm can write {firm}, {first},
// {fee}, {emergency_fee} and {zone}. Words that can't be read fall back to Intake's, so a
// page is never lost over them.
func (s *Server) clientWords(ctx context.Context, blanks map[string]string) map[string]string {
	saved, err := s.savedClientWords(ctx)
	if err != nil {
		s.c.Log.Print("intake: the firm's wording could not be read")
	}
	out := map[string]string{}
	for _, w := range clientWordList {
		text := firstNonEmpty(saved[w.Key], w.Default)
		if w.Key == "expect" {
			text = filledLines(text, blanks)
		}
		out[w.Key] = fillBlanks(text, blanks)
	}
	return out
}

// filledLines drops a step about something that doesn't apply, such as a fee when there
// is none.
func filledLines(text string, blanks map[string]string) string {
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		empty := false
		for name, value := range blanks {
			empty = empty || value == "" && strings.Contains(line, "{"+name+"}")
		}
		if line = strings.TrimSpace(line); line != "" && !empty {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func fillBlanks(text string, blanks map[string]string) string {
	for name, value := range blanks {
		if value == "" {
			// A greeting with no name to put in it still reads as a sentence.
			text = strings.ReplaceAll(text, ", {"+name+"}", "")
		}
		text = strings.ReplaceAll(text, "{"+name+"}", value)
	}
	return strings.TrimSpace(text)
}

// clientWordSetup lists every text with what the firm wrote, for the settings page.
func (s *Server) clientWordSetup(ctx context.Context) ([]clientWord, error) {
	saved, err := s.savedClientWords(ctx)
	if err != nil {
		return nil, err
	}
	out := append([]clientWord(nil), clientWordList...)
	for i := range out {
		out[i].Words = saved[out[i].Key]
	}
	return out, nil
}

type clientWordPage struct {
	Page  string
	Words []clientWord
}

// clientWordPages groups the texts by the page they are on.
func (s *Server) clientWordPages(ctx context.Context) ([]clientWordPage, error) {
	all, err := s.clientWordSetup(ctx)
	if err != nil {
		return nil, err
	}
	var pages []clientWordPage
	for _, w := range all {
		if len(pages) == zero || pages[len(pages)-one].Page != w.Page {
			pages = append(pages, clientWordPage{Page: w.Page})
		}
		last := &pages[len(pages)-one]
		last.Words = append(last.Words, w)
	}
	return pages, nil
}

func (s *Server) clientWordsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	rows, err := s.clientWordSetup(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

// saveClientWordsAPI saves the texts sent and leaves the others. An empty one goes back to
// Intake's words.
func (s *Server) saveClientWordsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tx, err := s.c.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	for _, word := range clientWordList {
		if _, sent := m[word.Key]; !sent {
			continue
		}
		text := strings.TrimSpace(strings.ReplaceAll(str(m, word.Key), "\r\n", "\n"))
		if text == "" || text == word.Default {
			_, err = tx.ExecContext(r.Context(), `DELETE FROM client_words WHERE word_key=$1`, word.Key)
		} else {
			_, err = tx.ExecContext(r.Context(), `INSERT INTO client_words(word_key,words,updated_by,updated_at) VALUES($1,$2,$3,$4) ON CONFLICT(word_key) DO UPDATE SET words=EXCLUDED.words,updated_by=EXCLUDED.updated_by,updated_at=EXCLUDED.updated_at`, word.Key, text, v.UserID, s.now())
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"saved": true, "message": "Saved. Press See what clients see to read the pages as they do."})
}

// clientArea is a practice area the way a client chooses it.
type clientArea struct {
	ID    string `json:"practice_area_id"`
	Name  string `json:"practice_area"`
	Title string `json:"title"`
	About string `json:"about"`
	Place int    `json:"place"`
	Party bool   `json:"other_party"`
	// ReadFirst marks help whose cases the firm reads before it offers a time.
	ReadFirst bool   `json:"-"`
	Hidden    bool   `json:"hidden"`
	Suggest   string `json:"suggested_about"`
}

// Shown is the name a client reads.
func (a clientArea) Shown() string {
	if a.Title == "" && strings.EqualFold(a.Name, "Other") {
		return "Something else"
	}
	return firstNonEmpty(a.Title, a.Name)
}

// Says is the line under it.
func (a clientArea) Says() string { return firstNonEmpty(a.About, a.Suggest) }

// areaWords say what common practice areas are, for a firm that hasn't written its own.
var areaWords = []struct{ has, about string }{
	{"estate plan", "Wills, trusts, powers of attorney, healthcare directives"},
	{"family", "Divorce, custody, and other family matters"},
	{"business", "Starting a company, contracts, and partners"},
	{"guardian", "Caring for a child or an adult who needs help"},
	{"probate", "Settling a loved one's estate"},
	{"veteran", "Benefits, denied claims, and appeals"},
	{"criminal", "Charges, tickets, and your record"},
	{"real estate", "Buying, selling, deeds, and boundaries"},
	{"litigation", "Lawsuits and disputes"},
	{"administrative", "Licenses, agencies, and hearings"},
	{"immigration", "Visas, green cards, and citizenship"},
	{"injury", "Accidents and injuries"},
	{"employment", "Problems at work, pay, and contracts"},
	{"bankruptcy", "Debt and a fresh start"},
}

func suggestedAbout(name string) string {
	for _, w := range areaWords {
		if strings.Contains(strings.ToLower(name), w.has) {
			return w.about
		}
	}
	return ""
}

// clientAreas lists every active practice area in the order clients read them: the firm's
// order, then by name, with a catch-all last.
func (s *Server) clientAreas(ctx context.Context) ([]clientArea, error) {
	areas, err := s.activePracticeAreas(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT practice_area_id,title,about,place,other_party,hidden FROM client_areas`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	saved := map[string]clientArea{}
	for rows.Next() {
		var a clientArea
		if err := rows.Scan(&a.ID, &a.Title, &a.About, &a.Place, &a.Party, &a.Hidden); err != nil {
			return nil, err
		}
		saved[a.ID] = a
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]clientArea, zero, len(areas))
	for _, area := range areas {
		a, ok := saved[area.ID]
		if !ok {
			a.Party = strings.Contains(strings.ToLower(area.Name), "family")
		}
		a.ID, a.Name, a.Suggest = area.ID, area.Name, suggestedAbout(area.Name)
		out = append(out, a)
	}
	last := func(a clientArea) bool { return strings.EqualFold(a.Name, "Other") && a.Place == zero }
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if last(a) != last(b) {
			return last(b)
		}
		if (a.Place == zero) != (b.Place == zero) {
			return b.Place == zero
		}
		if a.Place != b.Place {
			return a.Place < b.Place
		}
		return a.Shown() < b.Shown()
	})
	return out, nil
}

// offeredAreas are the ones a client can choose. A firm that hid them all still gets
// clients, so then all are offered.
func (s *Server) offeredAreas(ctx context.Context) ([]clientArea, error) {
	all, err := s.clientAreas(ctx)
	if err != nil {
		return nil, err
	}
	offered := []clientArea{}
	for _, a := range all {
		if !a.Hidden {
			offered = append(offered, a)
		}
	}
	if len(offered) == zero {
		return all, nil
	}
	return offered, nil
}

func (s *Server) clientAreasAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	rows, err := s.clientAreas(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

func (s *Server) saveClientAreaAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	area := str(m, "practice_area_id")
	if err := s.validatePublicPracticeArea(r.Context(), area); err != nil {
		s.fail(w, r, err)
		return
	}
	place, sent := num(m, "place")
	if text := str(m, "place"); !sent && text != "" {
		if _, err := fmt.Sscan(text, &place); err != nil || place < zero {
			s.fail(w, r, unprocessable("Use a whole number for the place in the list, such as 1 for first.", nil))
			return
		}
	}
	if _, err := s.c.DB.ExecContext(r.Context(), `INSERT INTO client_areas(practice_area_id,title,about,place,other_party,hidden,updated_by,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT(practice_area_id) DO UPDATE SET title=EXCLUDED.title,about=EXCLUDED.about,place=EXCLUDED.place,other_party=EXCLUDED.other_party,hidden=EXCLUDED.hidden,updated_by=EXCLUDED.updated_by,updated_at=EXCLUDED.updated_at`,
		area, strings.TrimSpace(str(m, "title")), strings.TrimSpace(str(m, "about")), place, truth(m, "other_party"), truth(m, "hidden"), v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"practice_area_id": area, "saved": true})
}

// asksForParty reports whether someone choosing this practice area must name the other
// party.
func (s *Server) asksForParty(ctx context.Context, id string) (bool, error) {
	areas, err := s.clientAreas(ctx)
	if err != nil {
		return false, err
	}
	for _, a := range areas {
		if a.ID == id {
			return a.Party, nil
		}
	}
	return false, nil
}

// videoWord is the firm's name for a video meeting, as it reads in a sentence.
func videoWord(words map[string]string) string {
	if words["video_name"] == "Video" {
		return "video"
	}
	return words["video_name"]
}

var cityStateZIP = regexp.MustCompile(`([^,\n]*),?\s+([A-Z]{2})\s+([0-9]{5})\b`)

// homePlace is where the firm's own address says it is. Most of its clients share the
// state, so it is filled in for them. The city and ZIP only show what goes there.
type homePlace struct{ City, State, ZIP string }

func homeOf(address string) homePlace {
	found := cityStateZIP.FindStringSubmatch(address)
	if found == nil {
		return homePlace{}
	}
	home := homePlace{City: strings.TrimSpace(found[one]), State: found[two], ZIP: found[three]}
	if strings.ContainsAny(home.City, "0123456789") {
		// The street runs into the city, so there is no telling where it starts.
		home.City = ""
	}
	return home
}

// expectStep is one line of What to expect: its first sentence, and the rest.
type expectStep struct{ Lead, Rest string }

func expectSteps(text string) []expectStep {
	var out []expectStep
	for _, line := range strings.Split(text, "\n") {
		lead, rest, found := strings.Cut(strings.TrimSpace(line), ". ")
		if found {
			lead += "."
		}
		if lead != "" {
			out = append(out, expectStep{lead, rest})
		}
	}
	return out
}

// zoneWord names the firm's time zone the way people say it: Central, not CST.
func zoneWord(zone string) string {
	for names, word := range map[string]string{"EST EDT": "Eastern", "CST CDT": "Central", "MST MDT": "Mountain", "PST PDT": "Pacific", "AKST AKDT": "Alaska", "HST HDT": "Hawaii"} {
		for _, name := range strings.Fields(names) {
			if zone == name {
				return word
			}
		}
	}
	return zone
}

// kindProblem says a problem to a client the way a person at the front desk would. The
// JSON endpoints keep their own words, and so do problems that already say what to do.
func kindProblem(code, message string) string {
	switch code {
	case "unauthenticated", "csrf_required":
		return "This page was open for a while, so we closed it to keep your details safe. We're sorry about that. Please start again."
	case "rate_limited":
		return "We're getting a lot of requests from your connection. Please wait a minute and try again."
	case "slot_unavailable":
		return "We're sorry, that time was just taken. Please pick another one that works for you."
	case "calendar_unavailable":
		return "We can't see our calendar right now, so we can't confirm a time, and we're sorry. Please try again in a few minutes, or call us and we'll find a time together."
	case "step_claimed", "call_processing":
		return "We're still working on your last click. Please give it a few seconds, then try again. You won't be charged twice."
	case "card_declined":
		return "Your card wasn't approved, and you haven't been charged. Please try another card, or call us and we'll work it out with you."
	case "card_rejected":
		return "We couldn't read that card, and you haven't been charged. Please try again or use another card."
	case "payment_pending":
		return "Your bank is still confirming your payment. Please don't pay again. Give it a minute, then press the button once more, or call us."
	case "payment_recording_pending", "payment_continuation_pending":
		return "Your payment went through, and your appointment isn't finished yet. Please don't pay again. Press the button once more, or call us and we'll finish it for you."
	case "consult_fee_changed":
		return "Our consultation fee changed while you were here. Please look at the new amount before you go on. You haven't been charged."
	case "consult_fee_unset", "consult_fee_off", "core_unavailable":
		return "Something went wrong on our end, and we're sorry. Please try again in a few minutes, or call us and we'll help you ourselves."
	case "not_found":
		return "We couldn't find that page. Please start again, or call us and we'll help you."
	}
	return message
}
