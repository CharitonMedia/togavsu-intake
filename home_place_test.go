package intake

import "testing"

func TestHomeOfReadsTheFirmsAddress(t *testing.T) {
	for address, want := range map[string]homePlace{
		"100 Sample Street, Suite 2\nTestville, MO 65000": {City: "Testville", State: "MO", ZIP: "65000"},
		"100 Sample Street, North Testville, MO 65000":    {City: "North Testville", State: "MO", ZIP: "65000"},
		"100 Sample Street Testville, MO 65000-1234":      {State: "MO", ZIP: "65000"},
		"100 Sample Street\nTestville MO 65000":           {City: "Testville", State: "MO", ZIP: "65000"},
		"100 Sample Street":                               {},
		"":                                                {},
	} {
		if got := homeOf(address); got != want {
			t.Errorf("%q: got %+v, want %+v", address, got, want)
		}
	}
}
