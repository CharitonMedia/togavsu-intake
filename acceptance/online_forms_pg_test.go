package acceptance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The firm picks a form for each practice area, and a visitor answers the one for theirs.
func TestOnlineFormsByPracticeArea(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	k.setSetting("public_rate_per_minute", "200") // four visitors share this test's address
	own := func(title, question string) string {
		return k.str(k.wantOne(k.do(coretest.Admin, "POST", "/api/forms", "", map[string]any{"title": title, "definition": map[string]any{"tracks": []any{map[string]any{"id": "main", "title": "Main", "screens": []any{
			map[string]any{"id": "first", "title": "First", "fields": []any{map[string]any{"id": "client.full_name", "type": "text", "label": "Full name", "required": true}}},
			map[string]any{"id": "second", "title": "Second", "fields": []any{map[string]any{"id": "detail", "type": "text", "label": question}}},
		}}}}}), http.StatusOK, http.StatusCreated), "id")
	}
	wills, other := own("Sample wills form", "Who should have your clock?"), own("Sample other form", "Which county?")
	save := func(who, area, form string, code int) {
		t.Helper()
		k.want(k.do(who, "POST", "/api/online-forms", "", map[string]any{"practice_area_id": area, "form_id": form}), code)
	}
	visit := func(tag, want string) {
		t.Helper()
		_, _, page := bookPublic(k, "Avery", "Sample", k.email(tag), k.phone())
		if !strings.Contains(page.Body, want) {
			t.Fatalf("%s: %s", want, page.Body)
		}
	}
	save(coretest.Staff, k.PracticeArea, wills, http.StatusForbidden)
	save(coretest.Admin, k.PracticeArea, "missing", http.StatusUnprocessableEntity)
	save(coretest.Admin, "", other, http.StatusOK)
	visit("area-other", "Which county?")
	save(coretest.Admin, k.PracticeArea, wills, http.StatusOK)
	visit("area-wills", "Who should have your clock?")
	page := k.want(k.do(coretest.Admin, "GET", "/forms", "", nil), http.StatusOK)
	if !strings.Contains(page.Body, `<option value="`+wills+`" selected>Sample wills form</option>`) || !strings.Contains(page.Body, "Any other area") {
		t.Fatal(page.Body)
	}
	// An archived form stops being used, and so does one the firm takes away.
	k.want(k.do(coretest.Admin, "POST", "/api/forms/"+wills+"/archive", "", nil), http.StatusOK)
	visit("area-archived", "Which county?")
	save(coretest.Admin, "", "", http.StatusOK)
	visit("area-none", "What happened, in your own words")
}
