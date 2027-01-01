package intake

import (
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func TestFillKnownAnswers(t *testing.T) {
	p := leadPayload{First: "Avery", Last: "Sample", Email: "avery@example.test", Phone: "+16605550142", Situation: "A question.", City: "Testville"}
	answers := forms.Answers{"last_name": {Value: "Changed"}, "situation": {}}
	fillKnownAnswers(SeedForm(), answers, p)
	for id, want := range map[string]string{"first_name": "Avery", "last_name": "Changed", "email": "avery@example.test", "phone": "660-555-0142", "situation": ""} {
		if got := answers[id].StringValue(); got != want {
			t.Errorf("%s: %q", id, got)
		}
	}
	if a := answers["address"].AddressValue(); a.City != "Testville" {
		t.Error(a)
	}
	own := forms.Form{Tracks: []forms.Track{{Screens: []forms.Screen{{Fields: []forms.Field{{ID: "client.full_name", Type: forms.TypeText}, {ID: "spouse.full_name", Type: forms.TypeText}, {ID: "email", Type: forms.TypeMasked}}}}}}}
	answers = forms.Answers{}
	fillKnownAnswers(own, answers, p)
	if len(answers) != 1 || answers["client.full_name"].StringValue() != "Avery Sample" {
		t.Error(answers)
	}
	parts := forms.Form{Tracks: []forms.Track{{Screens: []forms.Screen{{Fields: []forms.Field{{ID: "client.cell_phone", Type: forms.TypeTel}, {ID: "client.address.street", Type: forms.TypeText}, {ID: "client.state", Type: forms.TypeSelect, Options: []forms.Option{{Value: "MO"}}}, {ID: "address.state", Type: forms.TypeSelect, Options: []forms.Option{{Value: "IA"}}}}}}}}}
	answers = forms.Answers{}
	fillKnownAnswers(parts, answers, leadPayload{Phone: "+16605550142", StreetAddress: "1 Sample Street", Region: "mo"})
	if len(answers) != 3 || answers["client.state"].StringValue() != "MO" || answers["client.address.street"].StringValue() != "1 Sample Street" {
		t.Error(answers)
	}
}
