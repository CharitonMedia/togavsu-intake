package intake

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// Someone whose case the firm reads first may have a deadline of their own, such as time to
// appeal a decision. The firm names the question that holds the decision's date and how long
// each kind of decision gives, and staff see the cases that run out first at the top. It is
// an estimate to sort by, and the person never sees it.

// What a deadline is for the list, in the order the list shows them. A case nobody can work
// a deadline out for comes before the ones that have time.
const (
	deadlinePassed   = "passed"
	deadlineCritical = "critical"
	deadlineUrgent   = "urgent"
	deadlineUnknown  = "unknown"
	deadlineSoon     = "soon"
	deadlineInTime   = "in_time"
)

var deadlineOrder = []string{deadlinePassed, deadlineCritical, deadlineUrgent, deadlineUnknown, deadlineSoon, deadlineInTime}

var deadlineLabels = map[string]string{
	deadlinePassed: "Deadline passed", deadlineCritical: "Critical", deadlineUrgent: "Urgent",
	deadlineUnknown: "Check the deadline", deadlineSoon: "Soon", deadlineInTime: "In time",
}

// deadlineRule is how long one kind of decision gives. An empty Kind is for any.
type deadlineRule struct {
	Kind                string
	Years, Months, Days int
}

var deadlineLine = regexp.MustCompile(`(?i)^(?:(.+?)\s*=\s*)?(\d{1,4})\s*(day|month|year)s?$`)

func parseDeadlineRules(text string) ([]deadlineRule, error) {
	rules := []deadlineRule{}
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		m := deadlineLine.FindStringSubmatch(line)
		if m == nil {
			return nil, unprocessable("Write how long they have as one rule on each line, such as 120 days, or Regional Office = 1 year.", nil)
		}
		kind, count, unit := m[one], m[two], m[three]
		n, err := strconv.Atoi(count)
		if err != nil {
			return nil, err
		}
		rule := deadlineRule{Kind: kind}
		switch strings.ToLower(unit) {
		case "year":
			rule.Years = n
		case "month":
			rule.Months = n
		default:
			rule.Days = n
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

// after is the last day someone has from the day of a decision. A year from February 29 is
// February 28, and a month from January 31 is the last day of February.
func (rule deadlineRule) after(day time.Time) time.Time {
	due := day.AddDate(rule.Years, rule.Months, zero)
	if due.Day() != day.Day() {
		due = due.AddDate(zero, zero, -due.Day())
	}
	return due.AddDate(zero, zero, rule.Days)
}

func formField(def forms.Form, id string) (forms.Field, bool) {
	for _, track := range def.Tracks {
		for _, screen := range track.Screens {
			for _, f := range screen.Fields {
				if f.ID == id {
					return f, true
				}
			}
		}
	}
	return forms.Field{}, false
}

// caseDue is the last day a person has, by what they answered, when it can be worked out.
func (a reviewArea) caseDue(def forms.Form, answers forms.Answers) (time.Time, bool) {
	day, err := time.Parse(time.DateOnly, answers.Get(a.DeadlineDate).StringValue())
	rules, rulesErr := parseDeadlineRules(a.DeadlineRules)
	if err != nil || rulesErr != nil || answers.Get(a.DeadlineDate).Unknown {
		return time.Time{}, false
	}
	value, label := "", ""
	if f, ok := formField(def, a.DeadlineKind); ok && !answers.Get(f.ID).Empty() {
		value, label = answers.Get(f.ID).StringValue(), answerText(f, answers.Get(f.ID))
	}
	for _, rule := range rules {
		if rule.Kind == "" || strings.EqualFold(rule.Kind, value) || strings.EqualFold(rule.Kind, label) {
			return rule.after(day), true
		}
	}
	return time.Time{}, false
}

// deadlineBands is how many days left make a case critical, urgent or soon.
type deadlineBands struct{ Critical, Urgent, Soon int }

func (s *Server) deadlineBands(ctx context.Context) (b deadlineBands, err error) {
	for key, to := range map[string]*int{"review_critical_days": &b.Critical, "review_urgent_days": &b.Urgent, "review_soon_days": &b.Soon} {
		if *to, err = s.intSetting(ctx, key); err != nil {
			return b, err
		}
	}
	return b, nil
}

func (b deadlineBands) of(due, today time.Time) string {
	left := func(days int) bool { return !due.After(today.AddDate(zero, zero, days)) }
	switch {
	case due.Before(today):
		return deadlinePassed
	case left(b.Critical):
		return deadlineCritical
	case left(b.Urgent):
		return deadlineUrgent
	case left(b.Soon):
		return deadlineSoon
	}
	return deadlineInTime
}

// caseDeadline is what staff see about one case's deadline, and nil where the firm set no
// rule for that kind of help.
func (s *Server) caseDeadline(ctx context.Context, a *reviewArea, c caseReview, bands deadlineBands, today time.Time) (map[string]any, error) {
	if a == nil || a.DeadlineDate == "" {
		return nil, nil
	}
	def, err := s.versionForm(ctx, c.VersionID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"deadline": deadlineUnknown, "deadline_label": deadlineLabels[deadlineUnknown]}
	if due, ok := a.caseDue(def, c.Answers); ok {
		band := bands.of(due, today)
		out["deadline"], out["deadline_label"] = band, deadlineLabels[band]
		out["deadline_on"], out["deadline_date"] = due.Format(time.DateOnly), due.Format("Jan 2, 2006")
	}
	return out, nil
}

// firmToday is today's date at the firm, as the plain day a form's dates are.
func (s *Server) firmToday(ctx context.Context, tok string) time.Time {
	now := s.now().In(s.location(ctx, tok))
	return time.Date(now.Year(), now.Month(), now.Day(), zero, zero, zero, zero, time.UTC)
}

// reviewQuestion is a question a firm can pick a deadline from.
type reviewQuestion struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// deadlineQuestions lists the dates in a form, and the questions with set answers.
func deadlineQuestions(def forms.Form) (dates, kinds []reviewQuestion) {
	for _, track := range def.Tracks {
		for _, screen := range track.Screens {
			for _, f := range screen.Fields {
				q := reviewQuestion{ID: f.ID, Label: f.Label}
				switch f.Type {
				case forms.TypeDate:
					dates = append(dates, q)
				case forms.TypeSelect, forms.TypeRadio:
					kinds = append(kinds, q)
				}
			}
		}
	}
	return dates, kinds
}

// checkDeadline refuses a rule the list could never use. Turning it off clears the rest.
func (s *Server) checkDeadline(ctx context.Context, a *reviewArea) error {
	if a.DeadlineDate == "" {
		a.DeadlineKind, a.DeadlineRules = "", ""
		return nil
	}
	_, ver, err := s.formHead(ctx, a.FormID)
	if err != nil {
		return err
	}
	def, err := parseDefinition(ver.Definition)
	if err != nil {
		return err
	}
	if f, ok := formField(def, a.DeadlineDate); !ok || f.Type != forms.TypeDate {
		return unprocessable("Pick a date question from this form for the deadline.", nil)
	}
	if f, ok := formField(def, a.DeadlineKind); a.DeadlineKind != "" && (!ok || f.Type != forms.TypeSelect && f.Type != forms.TypeRadio) {
		return unprocessable("Pick a question with set answers from this form for the kind of decision.", nil)
	}
	rules, err := parseDeadlineRules(a.DeadlineRules)
	if err != nil {
		return err
	}
	if len(rules) == zero {
		return unprocessable("Say how long they have, such as 120 days.", nil)
	}
	return nil
}
