package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func moduleSetting(c *coretest.Core, key, value string) {
	c.T.Helper()
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/modules/intake/settings", map[string]any{"settings": map[string]string{key: value}})
}

// A firm can have a consultation's calendar entry say who it's with and how, and the
// wording follows a change of format unless the firm has reworded the entry.
func TestConsultEventSaysWhoAndHow(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	moduleSetting(c, "consult_event_title", "Consultation: {client} ({format})")
	moduleSetting(c, "consult_event_details", "true")
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/firm.address", map[string]any{"value": "1 Sample St, Testville MO 63000"})
	var areas struct {
		Data []practiceArea `json:"data"`
	}
	if err := json.Unmarshal([]byte(c.Admin.Must(http.StatusOK, "GET", "/api/v1/practice-areas?active=true", nil).Body), &areas); err != nil || len(areas.Data) == 0 {
		t.Fatalf("no practice areas: %v", err)
	}
	payload, _ := json.Marshal(leadPayload{First: "Avery", Last: "Sample", Phone: "+16605550100", Email: "avery@example.test"})
	lead := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO leads(id,matter_id,source,step_reached,practice_area_id,payload_json,created_at,updated_at) VALUES ($1,$2,'public','booking',$3,$4,$5,$5)`, lead, c.Open, areas.Data[0].ID, string(payload), s.now()); err != nil {
		t.Fatal(err)
	}
	start := s.now().AddDate(0, 0, 5).Truncate(time.Minute)
	book := func(format, host string) map[string]any {
		t.Helper()
		event, err := s.publicCalendarEvent(ctx, lead, start, start.Add(30*time.Minute), format, host)
		if err != nil {
			t.Fatal(err)
		}
		return c.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil).JSON
	}
	got := book("in_person", "")
	notes, _ := got["notes"].(string)
	if got["title"] != "Consultation: Avery Sample (In person)" || got["location"] != "1 Sample St, Testville MO 63000" {
		t.Fatalf("%v", got)
	}
	for _, want := range []string{"Practice area: " + areas.Data[0].Name, "Consultation: standard", "Format: In person", "Phone: +16605550100", "Email: avery@example.test"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes %q don't say %q", notes, want)
		}
	}
	for range 2 {
		got = book("telephone", "")
		if got["title"] != "Consultation: Avery Sample (Telephone)" || got["location"] != "" && got["location"] != nil {
			t.Fatalf("after a change to telephone: %v", got)
		}
	}
	if got = book("in_person", ""); got["title"] != "Consultation: Avery Sample (In person)" {
		t.Fatalf("changed back: %v", got)
	}
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+got["id"].(string), map[string]any{"title": "Avery, bring the deed"})
	if got = book("telephone", ""); got["title"] != "Avery, bring the deed" {
		t.Fatalf("the firm's own title was replaced: %v", got)
	}
}

// Rewording the calendar title between two tries of one booking doesn't make the second
// try a different request, and the first wording stands.
func TestConsultTitleIsNotPartOfTheRetryDigest(t *testing.T) {
	plain, _, err := splitRequest("/api/v1/calendar-events", map[string]any{"title": consultTitle, "kind": "client_meeting"})
	if err != nil {
		t.Fatal(err)
	}
	worded, derived, err := splitRequest("/api/v1/calendar-events", map[string]any{"title": "Consultation: Avery", "notes": "Phone: 1", "kind": "client_meeting"})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := inputDigest(plain)
	b, _ := inputDigest(worded)
	if a != b || string(derived["title"]) != `"Consultation: Avery"` || string(derived["notes"]) != `"Phone: 1"` {
		t.Fatalf("%s %s %s", a, b, derived)
	}
}
