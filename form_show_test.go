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

// A question that either form requires stays required, and one with other limits is asked
// on its own.
func TestCombinedFormsKeepWhatEachRequires(t *testing.T) {
	form := func(id string, fields ...forms.Field) forms.Form {
		return forms.Form{ID: id, Tracks: []forms.Track{{ID: "main", Screens: []forms.Screen{{ID: id + "-you", Fields: fields}}}}}
	}
	field := func(id string, change func(*forms.Field)) forms.Field {
		f := forms.Field{ID: id, Type: forms.TypeText, AllowUnknown: true}
		if change != nil {
			change(&f)
		}
		return f
	}
	required := func(f *forms.Field) { f.Required = true }
	married := &forms.Condition{Field: "married", Op: forms.OpEq, Value: "yes"}
	a := form("a", field("married", nil), field("name", nil), field("born", nil), field("zip", nil), field("city", required), field("spouse", nil))
	b := form("b", field("name", func(f *forms.Field) { f.Required, f.AllowUnknown = true, false }), field("born", required),
		field("zip", func(f *forms.Field) { f.Pattern = `^[0-9]{5}$` }), field("city", nil),
		field("spouse", func(f *forms.Field) { f.Required, f.When = true, married }))
	both, renamed := combineForms([]forms.Form{a, b})
	both.ID, both.Title = "both", "Both"
	if err := validateDefinition(both); err != nil {
		t.Fatal(err)
	}
	type want struct{ required, unknown bool }
	for id, w := range map[string]want{"name": {true, false}, "born": {true, true}, "zip": {false, true}, "b.zip": {false, true},
		"city": {true, true}, "spouse": {false, true}, "b.spouse": {true, true}} {
		f, ok := both.FieldByID(id)
		if !ok || f.Required != w.required || f.AllowUnknown != w.unknown {
			t.Errorf("%s: found %v, required %v, I don't know %v; want %+v", id, ok, f.Required, f.AllowUnknown, w)
		}
	}
	if len(renamed[1]) != 2 {
		t.Error(renamed)
	}
	if f := a.Tracks[0].Screens[0].Fields[1]; f.Required {
		t.Error("combining changed the form it read")
	}
}
