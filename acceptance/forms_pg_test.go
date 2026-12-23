package acceptance

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// MOD-ITK-09: the seed questionnaire renders for a client, autosaves, works offline and
// syncs, submits, and stays editable with every edit audited.
func TestMODITK09Questionnaire(t *testing.T) {
	k := installed(t)
	k.firm()
	seed := k.want(k.do(coretest.Admin, "GET", "/forms", "", nil), http.StatusOK).Body
	low := strings.ToLower(seed)
	for _, phrase := range []string{"about you", "contact", "other people", "what happened", "deadline", "document", "heard about", "consent"} {
		if !strings.Contains(low, phrase) {
			t.Errorf("seed questionnaire is missing %q", phrase)
		}
	}
	for _, banned := range []string{"example law", "jordan", "notary", "veteran", "estate planning", "kirksville"} {
		if strings.Contains(low, banned) {
			t.Errorf("seed questionnaire contains %q", banned)
		}
	}
	staffQ := k.want(k.do(coretest.Staff, "GET", "/matter/questionnaires?matter_id="+k.Open, k.Open, nil), http.StatusOK).Body
	staffAPI := k.want(k.do(coretest.Staff, "GET", "/api/matters/"+k.Open+"/questionnaires", k.Open, nil), http.StatusOK).Body
	if strings.Contains(staffQ+staffAPI, "Client portal not installed") {
		t.Fatal("a denied modules-list read must not claim the client portal is absent")
	}

	send := k.sendForm("", k.Open, k.ClientContact)
	page := k.want(k.do(coretest.ClientRole, "GET", "/client/questionnaire?matter_id="+k.Open, k.Open, nil), http.StatusOK).Body
	if !strings.Contains(page, "TogavsuFormsOffline") && !strings.Contains(page, "togavsu-forms-offline") {
		t.Fatal("the client questionnaire has no offline queue")
	}
	if !strings.Contains(page, "What happened") {
		t.Fatal("the client questionnaire did not render")
	}
	k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "situation", "A sample contract dispute in 2026."), http.StatusNoContent)
	if k.moduleCount(`SELECT count(*) FROM answers WHERE send_id = $1 AND question_id = 'situation'`, send) != 1 {
		t.Fatal("autosave did not keep one answer row")
	}
	k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "situation", "Updated while the browser was offline.", "X-Togavsu-Forms-Offline", "1"), http.StatusNoContent)
	if k.moduleCount(`SELECT count(*) FROM answers WHERE send_id = $1 AND question_id = 'situation'`, send) != 1 {
		t.Fatal("the offline sync added a second answer row")
	}
	got := k.answer(coretest.ClientRole, send, k.Open, "situation")
	if got != "Updated while the browser was offline." {
		t.Fatalf("synced value: %s", got)
	}
	k.submitQuestionnaire(coretest.ClientRole, send, k.Open)
	k.want(k.editAnswer(coretest.ClientRole, send, k.Open, "situation", "Staff endpoint is forbidden."), http.StatusForbidden)
	k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "situation", "Still editable after submit."), http.StatusNoContent)
	if got := k.answer(coretest.ClientRole, send, k.Open, "situation"); got != "Still editable after submit." {
		t.Fatalf("post-submit client autosave: %s", got)
	}
	if k.moduleCount(`SELECT count(*) FROM answer_edits e JOIN answers a ON a.id = e.answer_id
		WHERE a.send_id = $1 AND a.question_id = 'situation' AND e.old_value_json <> e.new_value_json AND e.editor_role <> ''`, send) < 1 {
		t.Fatal("an edit was not audited with the old value, the new value and the editor role")
	}

	t.Run("firm users", func(t *testing.T) {
		for _, who := range []string{coretest.Staff, coretest.Attorney} {
			if r := k.do(who, "GET", "/api/matters/"+k.Open+"/questionnaires", k.Open, nil); r.Code != http.StatusOK {
				t.Fatalf("%s can't open the matter's questionnaires: %d %s", who, r.Code, r.Body)
			}
		}
	})
}

func (k *kit) answerValue(r coretest.Resp) string {
	k.t.Helper()
	if s, _ := r.JSON["value"].(string); s != "" {
		return s
	}
	if ans, _ := r.JSON["answer"].(map[string]any); ans != nil {
		if s, _ := ans["value"].(string); s != "" {
			return s
		}
	}
	return ""
}

func (k *kit) answer(who, send, matter, field string) string {
	k.t.Helper()
	r := k.want(k.do(who, "GET", "/api/sends/"+send, matter, nil), http.StatusOK)
	answers, _ := r.JSON["answers"].(map[string]any)
	item, _ := answers[field].(map[string]any)
	if s, ok := item["value"].(string); ok && s != "" {
		return s
	}
	k.t.Fatalf("answer %s: %s", field, r.Body)
	return ""
}

func (k *kit) submitQuestionnaire(who, send, matter string) {
	k.t.Helper()
	k.want(k.do(who, "POST", "/api/sends/"+send+"/autosave", matter, map[string]any{
		"answers": map[string]any{
			"first_name": map[string]any{"value": "Avery"},
			"last_name":  map[string]any{"value": "Sample"},
			"email":      map[string]any{"value": "avery.sample@example.test"},
			"phone":      map[string]any{"value": "+15555550100"},
			"situation":  map[string]any{"value": "A sample contract dispute in 2026."},
			"consent":    map[string]any{"value": true},
		},
	}), http.StatusNoContent)
	k.want(k.do(who, "POST", "/api/sends/"+send+"/submit", matter, map[string]any{}), http.StatusOK)
}

// MOD-ITK-10: a masked SSN with a leading zero saves, reads back exactly, and is absent
// from the table, the log, events and every client response. Attorneys, staff and
// admins read it as the core contact shows an SSN (see TestStaffReadSSNAndContactCopy).
func TestMODITK10MaskedSSN(t *testing.T) {
	k := installed(t)
	k.firm()
	const ssn = "012345678"
	send := k.sendForm("", k.Open, k.ClientContact)
	saved := k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "ssn", ssn), http.StatusNoContent)
	if strings.Contains(saved.Body, ssn) {
		t.Fatalf("autosave echoed the SSN: %s", saved.Body)
	}
	view := k.want(k.do(coretest.ClientRole, "GET", "/api/sends/"+send, k.Open, nil), http.StatusOK).Body
	if strings.Contains(view, ssn) {
		t.Fatal("the questionnaire response contains the SSN in plain text")
	}
	read := k.want(k.do(coretest.ClientRole, "GET", "/api/sends/"+send+"/answers/ssn", k.Open, nil), http.StatusOK)
	if k.answerValue(read) != "***-**-****" || strings.Contains(read.Body, ssn) || k.revealSSN(send) != ssn {
		t.Fatalf("the SSN did not read back with its leading zero: %s", read.Body)
	}
	stored := k.moduleString(`SELECT coalesce(string_agg(value_json, ''), '') FROM answers WHERE send_id = $1`, send)
	edits := k.moduleString(`SELECT coalesce(string_agg(old_value_json || new_value_json, ''), '') FROM answer_edits e
		JOIN answers a ON a.id = e.answer_id WHERE a.send_id = $1`, send)
	if strings.Contains(stored, ssn) || strings.Contains(edits, ssn) {
		t.Fatal("the SSN is stored in plain text")
	}
	if !strings.Contains(stored, "enc:v1:") && stored != "" {
		t.Fatalf("masked answer is not sealed: %s", stored)
	}
	home := k.do(coretest.Staff, "GET", "/home", "", nil).Body
	ev := k.Admin.Must(http.StatusOK, "GET", "/api/v1/events?limit=100", nil).Body
	if strings.Contains(home, ssn) || strings.Contains(ev, ssn) || strings.Contains(k.logs.String(), ssn) {
		t.Fatal("the SSN appeared in a list, an event or the log")
	}
}

// Attorneys, staff and admins read the SSN answer in full, the send view shows them the
// last four digits, and the client still sees it masked. A client's save does not reach
// the contact; the next firm person who opens the answers copies it to the contact's
// core identifier, once.
func TestStaffReadSSNAndContactCopy(t *testing.T) {
	k := installed(t)
	k.firm()
	const ssn = "012345678"
	send := k.sendForm("", k.Open, k.ClientContact)
	k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "ssn", ssn), http.StatusNoContent)
	contactIdentifier := func() string {
		r := k.Attorney.Must(http.StatusOK, "GET", "/api/v1/contacts/"+k.ClientContact, nil)
		v, _ := r.JSON["identifier"].(string)
		return v
	}
	if got := contactIdentifier(); got != "" {
		t.Fatalf("a client's save wrote the contact identifier: %q", got)
	}
	client := k.want(k.do(coretest.ClientRole, "GET", "/api/sends/"+send+"/answers/ssn", k.Open, nil), http.StatusOK)
	if k.answerValue(client) != "***-**-****" || strings.Contains(client.Body, ssn) || strings.Contains(client.Body, "5678") {
		t.Fatalf("the client read was not masked: %s", client.Body)
	}
	clientView := k.want(k.do(coretest.ClientRole, "GET", "/api/sends/"+send, k.Open, nil), http.StatusOK).Body
	if strings.Contains(clientView, ssn) || strings.Contains(clientView, "***-**-5678") {
		t.Fatalf("the client view showed SSN digits: %s", clientView)
	}
	for _, who := range []string{coretest.Staff, coretest.Attorney, coretest.Admin} {
		read := k.want(k.do(who, "GET", "/api/sends/"+send+"/answers/ssn", k.Open, nil), http.StatusOK)
		if k.answerValue(read) != ssn || read.JSON["masked"] != "***-**-5678" {
			t.Fatalf("%s could not read the SSN: %s", who, read.Body)
		}
		view := k.want(k.do(who, "GET", "/api/sends/"+send, k.Open, nil), http.StatusOK).Body
		if !strings.Contains(view, "***-**-5678") || strings.Contains(view, ssn) {
			t.Fatalf("%s send view: %s", who, view)
		}
		page := k.do(who, "GET", "/matter/answers/"+send, k.Open, nil)
		if page.Code != http.StatusOK || !strings.Contains(page.Body, "***-**-5678") || !strings.Contains(page.Body, ssn) || !strings.Contains(page.Body, "<summary>Show</summary>") {
			t.Fatalf("%s answers page: %d %s", who, page.Code, page.Body)
		}
	}
	if got := contactIdentifier(); got != ssn {
		t.Fatalf("opening the answers did not copy the SSN to the contact: %q", got)
	}
	copied := k.moduleString(`SELECT sealed_answer FROM identifier_copies WHERE send_id = $1`, send)
	if copied == "" || strings.Contains(copied, ssn) {
		t.Fatalf("copy mark: %q", copied)
	}
	// A firm edit copies the new number at once.
	const changed = "987654321"
	k.want(k.do(coretest.Attorney, "POST", "/api/sends/"+send+"/answers/ssn", k.Open, map[string]any{"value": changed}), http.StatusOK)
	if got := contactIdentifier(); got != changed {
		t.Fatalf("a firm edit did not copy the new SSN: %q", got)
	}
	ev := k.Admin.Must(http.StatusOK, "GET", "/api/v1/events?limit=100", nil).Body
	if strings.Contains(ev, ssn) || strings.Contains(ev, changed) || strings.Contains(k.logs.String(), ssn) || strings.Contains(k.logs.String(), changed) {
		t.Fatal("the SSN appeared in an event or the log")
	}
	stored := k.moduleString(`SELECT coalesce((SELECT string_agg(value_json, '') FROM answers WHERE send_id = $1), '') || coalesce((SELECT sealed_answer FROM identifier_copies WHERE send_id = $1), '')`, send)
	if strings.Contains(stored, ssn) || strings.Contains(stored, changed) {
		t.Fatal("the SSN is stored in plain text")
	}
}

// Listing or opening an older questionnaire send must never overwrite the contact's
// identifier with an older SSN when a newer send has an SSN answer.
func TestOlderSendDoesNotOverwriteNewerContactIdentifier(t *testing.T) {
	k := installed(t)
	k.firm()
	const olderSSN = "011111111"
	const newerSSN = "022222222"
	const editedSSN = "033333333"
	contactIdentifier := func() string {
		r := k.Attorney.Must(http.StatusOK, "GET", "/api/v1/contacts/"+k.ClientContact, nil)
		v, _ := r.JSON["identifier"].(string)
		return v
	}

	older := k.sendForm("", k.Open, k.ClientContact)
	k.want(k.saveAnswer(coretest.ClientRole, older, k.Open, "ssn", olderSSN), http.StatusNoContent)
	newerResp := k.want(k.do(coretest.Staff, "POST", "/api/matters/"+k.Open+"/questionnaires", k.Open, map[string]any{
		"contact_id": k.ClientContact,
		"send_again": true,
	}), http.StatusCreated)
	newer := k.str(newerResp, "id")
	k.want(k.saveAnswer(coretest.ClientRole, newer, k.Open, "ssn", newerSSN), http.StatusNoContent)

	if got := contactIdentifier(); got != "" {
		t.Fatalf("client saves wrote the contact identifier: %q", got)
	}
	// Opening the matter's questionnaires list processes sends in created_at DESC order
	// (newer, then older). Only the newer SSN should land on the contact.
	k.want(k.do(coretest.Attorney, "GET", "/api/matters/"+k.Open+"/questionnaires", k.Open, nil), http.StatusOK)
	if got := contactIdentifier(); got != newerSSN {
		t.Fatalf("listSends overwrote newer SSN with older send: got %q, want %q", got, newerSSN)
	}
	// Opening the older send directly must still leave the newer SSN intact.
	k.want(k.do(coretest.Attorney, "GET", "/api/sends/"+older, k.Open, nil), http.StatusOK)
	if page := k.do(coretest.Attorney, "GET", "/matter/answers/"+older, k.Open, nil); page.Code != http.StatusOK {
		t.Fatalf("older answers page: %d %s", page.Code, page.Body)
	}
	if got := contactIdentifier(); got != newerSSN {
		t.Fatalf("opening older send overwrote newer SSN: got %q, want %q", got, newerSSN)
	}
	// Editing the older send makes its SSN the newest answer, so it now updates the contact.
	k.want(k.do(coretest.Attorney, "POST", "/api/sends/"+older+"/answers/ssn", k.Open, map[string]any{"value": editedSSN}), http.StatusOK)
	if got := contactIdentifier(); got != editedSSN {
		t.Fatalf("editing older send did not copy newer SSN: got %q, want %q", got, editedSSN)
	}
}

// MOD-ITK-11: a renamed EXE is refused by magic bytes. A PDF lands as a core file on the
// matter, visible to the client, and the client can delete their own.
func TestMODITK11Upload(t *testing.T) {
	k := installed(t)
	k.firm()
	send := k.sendForm("", k.Open, k.ClientContact)
	filesBefore := k.Count(`SELECT count(*) FROM core.files WHERE matter_id = $1`, k.Open)
	exe := k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/uploads", k.Open, &form{
		fields: map[string]string{"question_id": "papers"}, fileName: "statement.pdf", data: []byte("MZ\x90\x00not-a-pdf"),
	})
	if exe.Code < 400 || k.Count(`SELECT count(*) FROM core.files WHERE matter_id = $1`, k.Open) != filesBefore {
		t.Fatalf("renamed exe: %d %s", exe.Code, exe.Body)
	}
	pdf := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n")
	up := k.want(k.do(coretest.ClientRole, "POST", "/api/sends/"+send+"/uploads", k.Open, &form{
		fields: map[string]string{"question_id": "papers"}, fileName: "statement.pdf", data: pdf,
	}), http.StatusCreated)
	fileID := k.str(up, "file_id")
	meta := k.Admin.Must(http.StatusOK, "GET", "/api/v1/files/"+fileID, nil)
	if meta.JSON["matter_id"] != k.Open || meta.JSON["shared_with_client"] != true {
		t.Fatalf("file: %s", meta.Body)
	}
	if k.Client.Do("GET", "/api/v1/files/"+fileID, nil).Code != http.StatusOK {
		t.Fatal("the client cannot read their upload")
	}
	k.want(k.do(coretest.ClientRole, "DELETE", "/api/uploads/"+k.str(up, "id"), k.Open, nil), http.StatusOK)
	after := k.Client.Do("GET", "/api/v1/files/"+fileID, nil)
	if after.Code == http.StatusOK && (after.JSON["trashed_at"] == nil || after.JSON["trashed_at"] == "") {
		t.Fatal("the client delete left the file active")
	}
}

// MOD-ITK-12: editing a form makes a new version. An answer given on version 1 still
// shows against version 1.
func TestMODITK12FormVersion(t *testing.T) {
	k := installed(t)
	k.firm()
	formID := k.createForm()
	send := k.sendForm(formID, k.Open, k.ClientContact)
	k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "situation", "Answer on version 1."), http.StatusNoContent)
	v1 := k.moduleString(`SELECT fv.version_number::text FROM form_sends s JOIN form_versions fv ON fv.id = s.form_version_id WHERE s.id = $1`, send)
	if v1 != "1" {
		t.Fatalf("send is on version %s", v1)
	}
	cur := k.want(k.do(coretest.Admin, "GET", "/api/forms/"+formID, "", nil), http.StatusOK)
	k.want(k.do(coretest.Admin, "POST", "/api/forms/"+formID, "", map[string]any{
		"title": "General firm intake revised", "definition": cur.JSON["definition"],
	}), http.StatusCreated)
	if k.moduleCount(`SELECT count(*) FROM form_versions WHERE form_id = $1`, formID) < 2 {
		t.Fatal("editing the form did not make a new version")
	}
	still := k.moduleString(`SELECT fv.version_number::text FROM form_sends s JOIN form_versions fv ON fv.id = s.form_version_id WHERE s.id = $1`, send)
	if still != "1" || k.answer(coretest.ClientRole, send, k.Open, "situation") != "Answer on version 1." {
		t.Fatalf("version 1 answer moved to version %s", still)
	}
	for _, aud := range []string{"staff", "client", "public"} {
		r := k.do(coretest.Admin, "GET", "/api/forms/"+formID+"/preview?audience="+aud, "", nil)
		if r.Code != http.StatusOK {
			t.Fatalf("preview %s: %d %s", aud, r.Code, r.Body)
		}
	}
}

// MOD-ITK-13: a disqualifier flags the answer for staff and the client can still submit.
func TestMODITK13Disqualifier(t *testing.T) {
	k := installed(t)
	k.firm()
	send := k.sendForm("", k.Open, k.ClientContact)
	k.want(k.saveAnswer(coretest.ClientRole, send, k.Open, "already_represented", true), http.StatusNoContent)
	k.submitQuestionnaire(coretest.ClientRole, send, k.Open)
	staff := k.want(k.do(coretest.Staff, "GET", "/api/sends/"+send, k.Open, nil), http.StatusOK).Body
	home := k.do(coretest.Staff, "GET", "/api/home", "", nil).Body
	if !strings.Contains(staff+home, "already have a lawyer") {
		t.Fatalf("staff cannot see the flag: %s", staff)
	}
	if k.moduleCount(`SELECT count(*) FROM form_sends WHERE id = $1 AND state = 'submitted'`, send) != 1 {
		t.Fatal("the flagged questionnaire did not submit")
	}
}

// revealSSN decrypts the sealed answer with the module's secret. The HTTP
// questionnaire never returns the plain number.
func (k *kit) revealSSN(send string) string {
	k.t.Helper()
	raw := k.moduleString(`SELECT value_json FROM answers WHERE send_id = $1 AND question_id = 'ssn'`, send)
	var ans struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(raw), &ans); err != nil || ans.Value == "" {
		k.t.Fatalf("sealed answer: %s", raw)
	}
	req, err := http.NewRequest(http.MethodGet, k.modCore+"/api/v1/modules/intake/secrets/intake-ssn", nil)
	if err != nil {
		k.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+k.modToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		k.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		k.t.Fatalf("secret: %d %s", res.StatusCode, b)
	}
	var secret struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(b, &secret); err != nil {
		k.t.Fatal(err)
	}
	plain, err := forms.DecryptMasked(context.Background(), secretStore{secret.Value}, "intake-ssn", ans.Value)
	if err != nil {
		k.t.Fatal(err)
	}
	return plain
}

type secretStore struct{ value string }

func (s secretStore) PutSecret(context.Context, string, string) error { return nil }
func (s secretStore) GetSecret(context.Context, string) (string, error) {
	return s.value, nil
}
