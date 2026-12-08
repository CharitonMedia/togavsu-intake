package acceptance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestReviewFormRulesAndTriage(t *testing.T) {
	k := installed(t)
	k.firm()
	field := func(id, label string) map[string]any { return map[string]any{"id": id, "label": label, "type": "text"} }
	shared := map[string]any{"id": "shared", "title": "Shared screen", "fields": []any{field("shared_answer", "Shared answer")}}
	track := func(id, label string) map[string]any {
		return map[string]any{"id": id, "title": label, "screens": []any{shared, map[string]any{"id": id + "-screen", "title": label, "fields": []any{field(id+"-answer", label+" answer")}}}}
	}
	definition := map[string]any{"id": "synthetic-triage", "title": "Synthetic triage", "tracks": []any{track("a", "Track A"), track("b", "Track B")}}
	form := k.str(k.want(k.do(coretest.Admin, "POST", "/api/forms", "", map[string]any{"definition": definition, "triage_maps": map[string][]string{"a_dispute": {"a", "b"}}}), http.StatusCreated), "id")
	send := k.str(k.want(k.do(coretest.Attorney, "POST", "/api/matters/"+k.Open+"/questionnaires", k.Open, map[string]any{"contact_id": k.ClientContact, "form_id": form, "track": "a_dispute"}), http.StatusCreated), "id")
	page := k.want(k.do(coretest.ClientRole, "GET", "/client/questionnaire?matter_id="+k.Open, k.Open, nil), http.StatusOK)
	if strings.Count(page.Body, "Shared screen") != 1 || !strings.Contains(page.Body, "Track A") || !strings.Contains(page.Body, "Track B") {
		t.Fatalf("triage did not merge shared screens: %s", page.Body)
	}
	k.want(k.do(coretest.Admin, "POST", "/api/forms/"+form, "", map[string]any{"definition": definition, "triage_maps": map[string][]string{"a_dispute": {"b"}}, "disqualifiers": []any{map[string]any{"field_id": "shared_answer", "op": "eq", "value": "review", "message": "Fresh rule for staff"}}}), http.StatusCreated)
	send2 := k.str(k.want(k.do(coretest.Attorney, "POST", "/api/matters/"+k.Open+"/questionnaires", k.Open, map[string]any{"contact_id": k.ClientContact, "form_id": form, "track": "a_dispute", "send_again": true}), http.StatusCreated), "id")
	k.want(k.saveAnswer(coretest.ClientRole, send2, k.Open, "shared_answer", "review"), http.StatusNoContent)
	k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send2+"/submit", k.Open, map[string]any{}), http.StatusOK)
	staff := k.want(k.do(coretest.Staff, "GET", "/api/sends/"+send2, k.Open, nil), http.StatusOK)
	if !strings.Contains(staff.Body, "Fresh rule for staff") {
		t.Fatal("saving a form lost new disqualifier rules")
	}
	// The two sends retain different maps and different version numbers.
	if k.moduleCount(`SELECT count(*) FROM triage_maps WHERE track_ids_json='["b"]'`) != 1 || k.moduleCount(`SELECT count(*) FROM form_sends WHERE id IN ($1,$2) AND form_version_id IN (SELECT id FROM form_versions WHERE form_id=$3)`, send, send2, form) != 2 {
		t.Fatal("versioned triage maps were lost")
	}
}
