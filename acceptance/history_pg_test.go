package acceptance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Questionnaires from the portal the firm used before arrive with their real dates and
// answers, finished or not, and nobody is told.
func TestQuestionnaireHistory(t *testing.T) {
	k := installed(t)
	k.firm()
	forms := k.want(k.do(coretest.Admin, "GET", "/api/forms", "", nil), http.StatusOK)
	list, _ := forms.JSON["data"].([]any)
	first, _ := list[0].(map[string]any)
	form, _ := first["id"].(string)
	old := func(source string, change map[string]any) map[string]any {
		q := map[string]any{"source_id": source, "matter_id": k.Open, "contact_id": k.ClientContact, "form_id": form,
			"started_at": "2026-06-01T15:00:00Z", "updated_at": "2026-06-03T15:00:00Z",
			"answers": map[string]any{"first_name": map[string]any{"value": "Avery"}, "ssn": map[string]any{"value": "012345678"}, "situation": map[string]any{"unknown": true}}}
		for key, v := range change {
			q[key] = v
		}
		return map[string]any{"questionnaires": []any{q}}
	}
	post := func(who string, body map[string]any) coretest.Resp {
		return k.do(who, "POST", "/api/questionnaire-history", "", body)
	}
	k.DeliverEvents()
	events, mail := k.Count(`SELECT count(*) FROM core.events`), k.DeliverMail()

	r := k.want(post(coretest.Admin, old("q1", nil)), http.StatusOK)
	rows, _ := r.JSON["data"].([]any)
	row, _ := rows[0].(map[string]any)
	send, _ := row["id"].(string)
	if row["added"] != true || send == "" {
		t.Fatalf("history: %s", r.Body)
	}
	// Unfinished: the client goes on where they stopped.
	view := k.want(k.do(coretest.ClientRole, "GET", "/api/sends/"+send, k.Open, nil), http.StatusOK)
	if view.JSON["state"] != "sent" || view.JSON["sent_at"] != "Jun. 1, 2026" || strings.Contains(view.Body, "012345678") {
		t.Fatalf("the client sees %s", view.Body)
	}
	if k.answer(coretest.ClientRole, send, k.Open, "first_name") != "Avery" || k.revealSSN(send) != "012345678" {
		t.Fatal("the answers changed on the way")
	}
	if k.moduleCount(`SELECT count(*) FROM answers WHERE value_json LIKE '%012345678%'`) != 0 {
		t.Fatal("the SSN is stored in plain text")
	}
	// The number the firm has on the contact stands: opening an old answer doesn't replace it.
	contact := "/api/v1/contacts/" + k.ClientContact
	k.Attorney.Must(http.StatusOK, "PATCH", contact, map[string]any{"identifier": "987654321"})
	k.want(k.do(coretest.Attorney, "GET", "/api/sends/"+send, k.Open, nil), http.StatusOK)
	if got := k.Attorney.Must(http.StatusOK, "GET", contact, nil).JSON["identifier"]; got != "987654321" {
		t.Fatalf("an old answer replaced the contact's number: %v", got)
	}
	// A new answer from the client is still copied there.
	k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "ssn", "012345679"), http.StatusNoContent)
	k.want(k.do(coretest.Attorney, "GET", "/api/sends/"+send, k.Open, nil), http.StatusOK)
	if got := k.Attorney.Must(http.StatusOK, "GET", contact, nil).JSON["identifier"]; got != "012345679" {
		t.Fatalf("the client's new number didn't reach the contact: %v", got)
	}
	k.submitQuestionnaire(coretest.ClientRole, send, k.Open)

	again := k.want(post(coretest.Admin, old("q1", nil)), http.StatusOK)
	if strings.Contains(again.Body, `"added":true`) || !strings.Contains(again.Body, send) {
		t.Fatalf("the same history again: %s", again.Body)
	}
	done := k.want(post(coretest.Admin, old("q2", map[string]any{"submitted_at": "2026-06-02T15:00:00Z"})), http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM form_sends WHERE state='submitted' AND submitted_at='2026-06-02T15:00:00Z'`) != 1 {
		t.Fatalf("a finished questionnaire: %s", done.Body)
	}
	if k.Count(`SELECT count(*) FROM core.events WHERE action = 'intake.questionnaire_sent'`) != 0 || k.DeliverMail() != mail {
		t.Fatal("bringing history over told somebody")
	}
	if n := k.Count(`SELECT count(*) FROM core.events WHERE action LIKE 'intake.%'`); n != 1 {
		t.Fatalf("%d intake events, want only the client's own submission (%d before)", n, events)
	}

	n := k.moduleCount(`SELECT (SELECT count(*) FROM form_sends) + (SELECT count(*) FROM answers) + (SELECT count(*) FROM questionnaire_history)`)
	for _, who := range []string{coretest.Attorney, coretest.Staff, coretest.ClientRole} {
		k.want(post(who, old("q3", nil)), http.StatusForbidden)
	}
	other := k.person("Riley", "Placeholder", "", "")
	for name, bad := range map[string]map[string]any{
		"not a client":       {"contact_id": other},
		"no such question":   {"answers": map[string]any{"no_such_question": map[string]any{"value": "x"}}},
		"changed later":      {"updated_at": "2099-06-03T15:00:00Z"},
		"submitted too soon": {"submitted_at": "2026-05-02T15:00:00Z"},
		"no old id":          {"source_id": ""},
	} {
		if r := post(coretest.Admin, old("q3", bad)); r.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
		}
	}
	if k.moduleCount(`SELECT (SELECT count(*) FROM form_sends) + (SELECT count(*) FROM answers) + (SELECT count(*) FROM questionnaire_history)`) != n {
		t.Fatal("a refused history wrote something")
	}
}
