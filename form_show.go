package intake

import (
	"bytes"
	"encoding/json"
	"html"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// A question or a section can depend on an earlier answer. The forms kit leaves out what
// doesn't apply to the answers it was given, so a follow-up to a question on the same page
// would never be asked. Intake draws those too, switched off, with their condition beside
// them, and pages/steps.js switches them on as the person answers. Nothing switched off is
// sent.

// renderAsked draws one section's questions as the kit does, follow-ups included.
func renderAsked(screen forms.Screen, answers forms.Answers, audience forms.Audience, opts forms.RenderOptions) (string, error) {
	var b bytes.Buffer
	part := forms.Screen{ID: screen.ID, Title: screen.Title}
	var rows strings.Builder
	draw := func() error {
		if part.Title == "" && len(part.Fields) == zero {
			return nil
		}
		err := forms.RenderScreen(&b, part, answers, audience, opts)
		part = forms.Screen{ID: screen.ID}
		return err
	}
	for _, field := range screen.Fields {
		if !field.VisibleTo(audience) {
			continue
		}
		// A number on file isn't shown again, and an empty box would look lost.
		if field.Type == forms.TypeMasked && !answers.Get(field.ID).Empty() {
			field.Placeholder = "Saved. Type it again to change it."
		}
		if err := rowRules(&rows, field); err != nil {
			return "", err
		}
		if field.When == nil {
			part.Fields = append(part.Fields, field)
			continue
		}
		if err := draw(); err != nil {
			return "", err
		}
		open, err := whenOpen("fieldset", "tv-when", field.When, answers, true)
		if err != nil {
			return "", err
		}
		b.WriteString(open)
		field.When = nil
		part.Fields = []forms.Field{field}
		if err := draw(); err != nil {
			return "", err
		}
		b.WriteString("</fieldset>\n")
	}
	if err := draw(); err != nil {
		return "", err
	}
	return strings.ReplaceAll(b.String(), `placeholder="Saved. Type it again`, `data-kept placeholder="Saved. Type it again`) + rows.String(), nil
}

// rowRules leaves steps.js the conditions of the questions inside one entry of a list. The
// kit draws those questions whatever the entry says.
func rowRules(b *strings.Builder, group forms.Field) error {
	if group.Type != forms.TypeRepeating {
		return nil
	}
	rules := map[string]*forms.Condition{}
	for _, field := range group.Fields {
		if field.When != nil {
			rules[field.ID] = field.When
		}
	}
	if len(rules) == zero {
		return nil
	}
	raw, err := json.Marshal(rules)
	if err == nil {
		b.WriteString(`<div hidden data-rows="` + html.EscapeString(group.ID) + `" data-row-when="` + html.EscapeString(string(raw)) + `"></div>`)
	}
	return err
}

func whenOpen(tag, class string, when *forms.Condition, answers forms.Answers, disable bool) (string, error) {
	raw, err := json.Marshal(when)
	if err != nil {
		return "", err
	}
	out := "<" + tag + ` class="` + class + `" data-when="` + html.EscapeString(string(raw)) + `"`
	if !forms.Eval(when, answers) {
		out += " hidden"
		if disable {
			out += " disabled"
		} else {
			out += " data-off"
		}
	}
	return out + ">", nil
}

// askedSection is a section of a form with its questions, and the condition that it and
// its track share.
type askedSection struct {
	Screen forms.Screen
	When   *forms.Condition
}

// askedSections lists the sections to draw. A form that uses one section in several tracks
// shows only those that apply now, since the two would answer to the same name.
func askedSections(def forms.Form, answers forms.Answers) []askedSection {
	seen, twice := map[string]bool{}, false
	for _, track := range def.Tracks {
		for _, screen := range track.Screens {
			twice = twice || seen[screen.ID]
			seen[screen.ID] = true
		}
	}
	var out []askedSection
	drawn := map[string]bool{}
	for _, track := range def.Tracks {
		for _, screen := range track.Screens {
			applies := forms.Eval(track.When, answers) && forms.Eval(screen.When, answers)
			if drawn[screen.ID] || twice && !applies {
				continue
			}
			drawn[screen.ID] = true
			when := screen.When
			if twice {
				when = nil
			} else if track.When != nil && when != nil {
				when = &forms.Condition{All: []forms.Condition{*track.When, *when}}
			} else if when == nil {
				when = track.When
			}
			out = append(out, askedSection{screen, when})
		}
	}
	return out
}

// wrap puts a section's questions in the markup pages/steps.js moves between.
func (a askedSection) wrap(questions string, answers forms.Answers) (string, error) {
	if a.When == nil {
		return sectionOpen(a.Screen) + questions + "</section>\n", nil
	}
	open, err := whenOpen("section", "form-step", a.When, answers, false)
	if err != nil {
		return "", err
	}
	off := ""
	if !forms.Eval(a.When, answers) {
		off = " disabled"
	}
	open = strings.Replace(open, "<section ", `<section data-step="`+html.EscapeString(a.Screen.ID)+`" `, one)
	return open + `<fieldset class="tv-when-all"` + off + ">" + questions + "</fieldset></section>\n", nil
}
