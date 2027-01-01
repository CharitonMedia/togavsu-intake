package intake

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// A follow-up is on the page, switched off, before the answer that asks for it.
func TestFollowUpsAreDrawn(t *testing.T) {
	married := &forms.Condition{Field: "married", Op: forms.OpEq, Value: "yes"}
	def := forms.Form{Tracks: []forms.Track{{ID: "main", Screens: []forms.Screen{
		{ID: "you", Title: "You", Fields: []forms.Field{
			{ID: "married", Type: forms.TypeRadio, Label: "Married?", Options: []forms.Option{{Value: "yes"}, {Value: "no"}}},
			{ID: "spouse", Type: forms.TypeText, Label: "Their name", When: married},
			{ID: "number", Type: forms.TypeMasked, SecretKey: "n"},
			{ID: "kids", Type: forms.TypeRepeating, Fields: []forms.Field{{ID: "passed", Type: forms.TypeBoolean}, {ID: "passed_on", Type: forms.TypeDate, When: &forms.Condition{Field: "passed", Op: forms.OpEq, Value: true}}}},
		}},
		{ID: "them", Title: "Them", When: married, Fields: []forms.Field{{ID: "since", Type: forms.TypeDate}}},
	}}}}
	draw := func(answers forms.Answers) string {
		t.Helper()
		page, err := publicQuestions(def, answers, nil)
		if err != nil {
			t.Fatal(err)
		}
		return string(page)
	}
	off := draw(forms.Answers{"number": {Value: "sealed"}})
	for _, want := range []string{`" hidden disabled>`, `name="spouse"`, `data-step="them"`, `data-off>`, `class="tv-when-all" disabled>`, `name="since"`, `data-kept placeholder="Saved.`, `data-rows="kids"`, `&#34;passed_on&#34;`} {
		if !strings.Contains(off, want) {
			t.Errorf("no %s in %s", want, off)
		}
	}
	if strings.Contains(off, "sealed") || strings.Count(off, "You</h2>") != 1 {
		t.Error(off)
	}
	on := draw(forms.Answers{"married": {Value: "yes"}})
	if strings.Contains(on, "disabled>") || strings.Contains(on, "data-off") || strings.Contains(on, "data-kept") {
		t.Error(on)
	}
}

func TestCombineForms(t *testing.T) {
	yes := func(field string) *forms.Condition {
		return &forms.Condition{Field: field, Op: forms.OpEq, Value: "yes"}
	}
	pick := func(id string, options ...string) forms.Field {
		f := forms.Field{ID: id, Type: forms.TypeSelect, Label: id}
		for _, o := range options {
			f.Options = append(f.Options, forms.Option{Value: o})
		}
		return f
	}
	name := forms.Field{ID: "name", Type: forms.TypeText}
	shared := forms.Screen{ID: "shared", Title: "You", Fields: []forms.Field{name}}
	when := func(f forms.Field, c *forms.Condition) forms.Field { f.When = c; return f }
	a := forms.Form{ID: "a", Tracks: []forms.Track{{ID: "main", Title: "A", Screens: []forms.Screen{shared,
		{ID: "one", Fields: []forms.Field{pick("method", "x", "y"), pick("more", "yes", "no"), when(pick("extra", "yes"), yes("more"))}},
		{ID: "a-review", Fields: []forms.Field{{ID: "about", Type: forms.TypeReadOnly}}}}}}}
	b := forms.Form{ID: "b", Tracks: []forms.Track{{ID: "main", Title: "B", Screens: []forms.Screen{shared,
		{ID: "one", Fields: []forms.Field{name, pick("method", "z"), when(pick("after", "yes"), yes("method")), pick("extra", "yes")}},
		{ID: "b-review", Fields: []forms.Field{{ID: "b-about", Type: forms.TypeReadOnly}}}}}}}
	both, renamed := combineForms([]forms.Form{a, b})
	both.ID, both.Title = "both", combinedTitle([]string{"A questionnaire", "B questionnaire"})
	if both.Title != "A and B questionnaire" || renamed[1]["method"] != "b.method" {
		t.Error(both.Title, renamed)
	}
	if err := validateDefinition(both); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, track := range both.Tracks {
		for _, screen := range track.Screens {
			line := track.ID + "/" + screen.ID + ":"
			for _, f := range screen.Fields {
				line += " " + f.ID
			}
			got = append(got, line)
		}
	}
	// Shared questions once, a question with other choices on its own, and one that the
	// first form asks only sometimes is asked again.
	want := "main/shared: name|main/one: method more extra|b.main/b.one: b.method after b.extra|b.main/b-review: b-about"
	if strings.Join(got, "|") != want {
		t.Errorf("%s\n%s", strings.Join(got, "|"), want)
	}
	if after, _ := both.FieldByID("after"); after.When.Field != "b.method" {
		t.Error(after.When)
	}
}
