package acceptance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Parse successful browser controls from rendered HTML. No context, CSRF,
// request key, send id, or draft is invented by these drivers.
type renderedForm struct {
	action  string
	fields  url.Values
	buttons map[string]string
	markup  string
}

var browserForms = regexp.MustCompile(`(?s)<form\b([^>]*)>(.*?)</form>`)
var browserControls = regexp.MustCompile(`(?s)<input\b[^>]*>|<textarea\b[^>]*>.*?</textarea>|<select\b[^>]*>.*?</select>|<button\b[^>]*>.*?</button>`)
var browserAttrs = regexp.MustCompile(`([\w-]+)(?:="([^"]*)")?`)

func controlAttrs(tag string) map[string]string {
	out := map[string]string{}
	if i := strings.Index(tag, ">"); i >= 0 {
		tag = tag[:i]
	}
	for _, a := range browserAttrs.FindAllStringSubmatch(tag, -1) {
		out[a[1]] = html.UnescapeString(a[2])
	}
	return out
}
func parseBrowserForms(page string) []renderedForm {
	page = regexp.MustCompile(`(?s)<template\b[^>]*>.*?</template>`).ReplaceAllString(page, "")
	out := []renderedForm{}
	for _, m := range browserForms.FindAllStringSubmatch(page, -1) {
		f := renderedForm{action: controlAttrs(m[1])["action"], fields: url.Values{}, buttons: map[string]string{}, markup: m[2]}
		for _, tag := range browserControls.FindAllString(m[2], -1) {
			a := controlAttrs(tag)
			name := a["name"]
			if name == "" {
				continue
			}
			if _, disabled := a["disabled"]; disabled {
				continue
			}
			switch {
			case strings.HasPrefix(tag, "<button"):
				f.buttons[a["value"]] = name
			case strings.HasPrefix(tag, "<textarea"):
				f.fields.Add(name, html.UnescapeString(tag[strings.Index(tag, ">")+1:strings.LastIndex(tag, "</textarea>")]))
			case strings.HasPrefix(tag, "<select"):
				var first string
				firstOption := true
				selected := false
				for _, o := range regexp.MustCompile(`(?s)<option\b([^>]*)>(.*?)</option>`).FindAllStringSubmatch(tag, -1) {
					oa := controlAttrs(o[1])
					if firstOption {
						first = oa["value"]
						firstOption = false
					}
					if _, ok := oa["selected"]; ok {
						f.fields.Add(name, oa["value"])
						selected = true
					}
				}
				if _, multiple := a["multiple"]; !selected && !multiple {
					f.fields.Add(name, first)
				}
			default:
				if a["type"] == "checkbox" || a["type"] == "radio" {
					if _, checked := a["checked"]; !checked {
						continue
					}
				}
				if a["type"] != "file" && a["type"] != "submit" {
					f.fields.Add(name, a["value"])
				}
			}
		}
		out = append(out, f)
	}
	return out
}
func browserField(t *testing.T, f *renderedForm, name, value string) {
	t.Helper()
	if _, ok := f.fields[name]; !ok {
		t.Fatalf("rendered form has no control %s", name)
	}
	f.fields.Set(name, value)
}
func browserClick(t *testing.T, f *renderedForm, value string) {
	t.Helper()
	name, ok := f.buttons[value]
	if !ok {
		t.Fatalf("rendered form has no button %s", value)
	}
	f.fields.Set(name, value)
}
func browserPost(t *testing.T, k *kit, u *coretest.User, f renderedForm, want int) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, k.URL+f.action, strings.NewReader(f.fields.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := u.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		t.Fatalf("browser POST %s: %d want %d: %s", f.action, resp.StatusCode, want, b)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("browser received %s: %s", resp.Header.Get("Content-Type"), b)
	}
	return string(b)
}
func browserGet(t *testing.T, k *kit, who, path, matter string) string {
	t.Helper()
	return k.want(k.do(who, "GET", path, matter, nil), http.StatusOK).Body
}
func browserFormAt(t *testing.T, page, ending string) renderedForm {
	t.Helper()
	for _, f := range parseBrowserForms(page) {
		if strings.HasSuffix(f.action, ending) {
			return f
		}
	}
	t.Fatalf("no rendered form ending %s: %s", ending, page)
	return renderedForm{}
}
func browserFormID(t *testing.T, page string) string {
	t.Helper()
	m := regexp.MustCompile(`/m/intake/forms/([a-f0-9]+)\?`).FindStringSubmatch(page)
	if len(m) != 2 {
		t.Fatalf("no form link: %s", page)
	}
	return m[1]
}

func TestFormsBrowserEditorAndQuestionnaire(t *testing.T) {
	k := installed(t)
	k.firm()
	// Use the approved synthetic fixture names on the existing core fixture.
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/contacts/"+k.ClientContact, map[string]any{"given_name": "Avery", "family_name": "Sample"})
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/matters/"+k.Open, map[string]any{"name": "Sample v. Placeholder"})
	for _, who := range []string{coretest.Staff, coretest.Attorney} {
		page := browserGet(t, k, who, "/forms", "")
		if !strings.Contains(page, "General intake questionnaire") {
			t.Fatal("forms list missing for staff")
		}
	}
	page := browserGet(t, k, coretest.Admin, "/forms/new", "")
	f := browserFormAt(t, page, "/api/forms")
	browserField(t, &f, "edit.definition.title", "General firm questions")
	browserField(t, &f, "edit.definition.tracks.0.screens.0.fields.0.id", "first_name")
	browserField(t, &f, "edit.definition.tracks.0.screens.0.fields.0.label", "First name")
	browserField(t, &f, "edit.definition.tracks.0.screens.0.fields.0.required", "true")
	browserClick(t, &f, "add:definition.tracks.0.screens")
	page = browserPost(t, k, k.Admin, f, http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM forms WHERE title='General firm questions'`) != 0 {
		t.Fatal("adding a screen saved the draft")
	}
	f = browserFormAt(t, page, "/api/forms")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.title", "Contact details")
	browserClick(t, &f, "add:definition.tracks.0.screens.1.fields")
	page = browserPost(t, k, k.Admin, f, http.StatusOK)
	f = browserFormAt(t, page, "/api/forms")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.fields.0.id", "email")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.fields.0.label", "Email")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.fields.0.type", "email")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.fields.0.required", "true")
	browserClick(t, &f, "save")
	page = browserPost(t, k, k.Admin, f, http.StatusOK)
	formID := browserFormID(t, page)
	// Send as non-admin staff using names from the rendered selects.
	page = browserGet(t, k, coretest.Staff, "/matter/send?matter_id="+k.Open, k.Open)
	if strings.Contains(page, "Client portal not installed") || !strings.Contains(page, "Avery Sample") {
		t.Fatalf("staff send page: %s", page)
	}
	f = browserFormAt(t, page, "/api/sends")
	browserField(t, &f, "form_id", formID)
	beforeMail := len(k.Mail.Messages())
	result := browserPost(t, k, k.Staff, f, http.StatusOK)
	if !strings.Contains(result, "portal") || strings.Contains(result, "Client portal not installed") {
		t.Fatalf("send result: %s", result)
	}
	if len(k.Mail.Messages()) != beforeMail+1 {
		t.Fatalf("questionnaire email not sent: %s", result)
	}
	mail := k.Mail.Messages()[beforeMail]
	if !strings.Contains(mail.Data, "/portal/intake/questionnaire") {
		t.Fatal("email omitted portal link")
	}
	browserPost(t, k, k.Staff, f, http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM form_sends`) != 1 || len(k.Mail.Messages()) != beforeMail+1 {
		t.Fatal("double click duplicated send or email")
	}
	send := k.moduleString(`SELECT id FROM form_sends LIMIT 1`)
	// A separate send needs a visible confirmation, and the confirmation retries once.
	page = browserGet(t, k, coretest.Staff, "/matter/send?matter_id="+k.Open, k.Open)
	f = browserFormAt(t, page, "/api/sends")
	browserField(t, &f, "form_id", formID)
	page = browserPost(t, k, k.Staff, f, http.StatusConflict)
	again := browserFormAt(t, page, "/api/sends")
	if !strings.Contains(again.markup, "Send again") {
		t.Fatal("duplicate did not ask Send again")
	}
	// Checkbox is present but unchecked, so the browser adds it only when selected.
	again.fields.Set("send_again", "true")
	browserPost(t, k, k.Staff, again, http.StatusOK)
	browserPost(t, k, k.Staff, again, http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM form_sends`) != 2 {
		t.Fatal("Send again did not create exactly one additional send")
	}
	// No matter context: choose a named send, then fill one form with one submit.
	list := browserGet(t, k, coretest.ClientRole, "/client/questionnaire", "")
	if !strings.Contains(list, "Sample v. Placeholder") {
		t.Fatal("client send selector omitted matter name")
	}
	page = browserGet(t, k, coretest.ClientRole, "/client/questionnaire?send_id="+send, "")
	if len(parseBrowserForms(page)) != 1 || strings.Count(page, ">Submit questionnaire</button>") != 1 || !strings.Contains(page, "Email (required)") || !strings.Contains(page, `required aria-required="true"`) {
		t.Fatalf("client form shape: %s", page)
	}
	cf := browserFormAt(t, page, "/submit")
	browserField(t, &cf, "first_name", "Avery")
	page = browserPost(t, k, k.Client, cf, http.StatusUnprocessableEntity)
	if !strings.Contains(page, "Please answer this question.") || !strings.Contains(page, `value="Avery"`) {
		t.Fatalf("inline validation lost answer: %s", page)
	}
	cf = browserFormAt(t, page, "/submit")
	browserField(t, &cf, "email", "avery@example.test")
	page = browserPost(t, k, k.Client, cf, http.StatusOK)
	if !strings.Contains(page, "Your answers have been submitted") || !strings.Contains(page, "Review or change your answers") {
		t.Fatalf("client success: %s", page)
	}
	// A new version changes only future sends.
	page = browserGet(t, k, coretest.Admin, "/forms/"+formID, "")
	ef := browserFormAt(t, page, "/api/forms/"+formID)
	browserField(t, &ef, "edit.definition.title", "General firm questions revised")
	browserClick(t, &ef, "save")
	browserPost(t, k, k.Admin, ef, http.StatusOK)
	if k.moduleString(`SELECT v.version_number::text FROM form_sends s JOIN form_versions v ON v.id=s.form_version_id WHERE s.id=$1`, send) != "1" {
		t.Fatal("old send changed version")
	}
	page = browserGet(t, k, coretest.Staff, "/matter/questionnaires?matter_id="+k.Open, k.Open)
	for _, word := range []string{"General firm questions", "Avery Sample", "Submitted", "1 of 1 answered", "Send another"} {
		if !strings.Contains(page, word) {
			t.Fatalf("matter tab omitted %s", word)
		}
	}
	details := browserFormAt(t, page, "/request-details")
	browserField(t, &details, "message", "Please tell us whether any dates have changed.")
	browserPost(t, k, k.Staff, details, http.StatusOK)
	if !strings.Contains(k.Staff.Must(http.StatusOK, "GET", "/api/v1/notes?matter_id="+k.Open, nil).Body, "Please tell us whether any dates have changed.") {
		t.Fatal("request details did not save the request")
	}
	page = browserGet(t, k, coretest.Staff, "/matter/answers/"+send, k.Open)
	af := browserFormAt(t, page, "/answers/first_name")
	browserField(t, &af, "first_name", "Avery Sample")
	browserPost(t, k, k.Staff, af, http.StatusOK)
	page = browserGet(t, k, coretest.Staff, "/matter/answers/"+send, k.Open)
	for _, word := range []string{"Avery Sample", "Avery", "staff", "Edit history", k.Staff.Name} {
		if !strings.Contains(page, word) {
			t.Fatalf("answer history omitted %s: %s", word, page)
		}
	}
	home := browserGet(t, k, coretest.Staff, "/home", "")
	if !strings.Contains(home, "Sample v. Placeholder") || !strings.Contains(home, "/matter/answers/"+send) {
		t.Fatal("submitted list omitted names or answer link")
	}
	// Both archive and copy are reachable through normal forms.
	page = browserGet(t, k, coretest.Admin, "/forms/"+formID, "")
	browserPost(t, k, k.Admin, browserFormAt(t, page, "/copy"), http.StatusOK)
	browserPost(t, k, k.Admin, browserFormAt(t, page, "/archive"), http.StatusOK)
	page = browserGet(t, k, coretest.Staff, "/forms", "")
	if !strings.Contains(page, "Archived") || !strings.Contains(page, "General firm questions revised copy") {
		t.Fatal("copy or archive absent from list")
	}
}

func TestFormsBrowserConditionsFlagsAndMailPermission(t *testing.T) {
	k := newKit(t)
	k.Install(k.signed)
	k.want(k.decide("mail:send", "client_access:read"), http.StatusOK)
	k.firm()
	page := browserGet(t, k, coretest.Admin, "/forms/new", "")
	f := browserFormAt(t, page, "/api/forms")
	browserField(t, &f, "edit.definition.title", "General firm review")
	browserField(t, &f, "edit.definition.tracks.0.screens.0.fields.0.id", "choice")
	browserField(t, &f, "edit.definition.tracks.0.screens.0.fields.0.label", "Do you need to tell us more?")
	browserField(t, &f, "edit.definition.tracks.0.screens.0.fields.0.type", "select")
	browserField(t, &f, "options.definition.tracks.0.screens.0.fields.0", "yes | Yes\nno | No")
	browserField(t, &f, "triage.new.option", "something_else")
	browserField(t, &f, "triage.new.tracks", "general")
	browserClick(t, &f, "add:definition.tracks.0.screens")
	page = browserPost(t, k, k.Admin, f, http.StatusOK)
	f = browserFormAt(t, page, "/api/forms")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.title", "More information")
	browserClick(t, &f, "add:definition.tracks.0.screens.1.when.all")
	page = browserPost(t, k, k.Admin, f, http.StatusOK)
	f = browserFormAt(t, page, "/api/forms")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.when.all.0.field", "choice")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.when.all.0.value", "yes")
	browserClick(t, &f, "add:definition.tracks.0.screens.1.fields")
	page = browserPost(t, k, k.Admin, f, http.StatusOK)
	f = browserFormAt(t, page, "/api/forms")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.fields.0.id", "situation")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.fields.0.label", "Tell us more")
	browserField(t, &f, "edit.definition.tracks.0.screens.1.fields.0.required", "true")
	browserClick(t, &f, "add:disqualifiers")
	page = browserPost(t, k, k.Admin, f, http.StatusOK)
	f = browserFormAt(t, page, "/api/forms")
	browserField(t, &f, "edit.disqualifiers.0.field_id", "choice")
	browserField(t, &f, "edit.disqualifiers.0.value", "yes")
	browserField(t, &f, "edit.disqualifiers.0.message", "Staff should review these details.")
	browserClick(t, &f, "save")
	page = browserPost(t, k, k.Admin, f, http.StatusOK)
	id := browserFormID(t, page)
	for _, aud := range []string{"staff", "client", "public"} {
		preview := browserGet(t, k, coretest.Staff, "/forms/"+id+"/preview?audience="+aud, "")
		if !strings.Contains(preview, "Preview as "+aud) {
			t.Fatal("preview audience missing")
		}
	}
	page = browserGet(t, k, coretest.Staff, "/matter/send?matter_id="+k.Open, k.Open)
	sf := browserFormAt(t, page, "/api/sends")
	browserField(t, &sf, "form_id", id)
	result := browserPost(t, k, k.Staff, sf, http.StatusOK)
	if !strings.Contains(result, "No email was sent because this client can&#39;t sign in to the portal yet.") || !strings.Contains(html.UnescapeString(result), "could not check this client's portal access") || strings.Contains(result, "Client portal not installed") {
		t.Fatalf("permission result: %s", result)
	}
	send := k.moduleString(`SELECT id FROM form_sends LIMIT 1`)
	page = browserGet(t, k, coretest.ClientRole, "/client/questionnaire", "")
	if at := strings.Index(page, "Tell us more"); at < 0 || !strings.Contains(page[strings.LastIndex(page[:at], "<section "):at], ` data-off><fieldset class="tv-when-all" disabled>`) {
		t.Fatal("condition did not hide unanswered screen")
	}
	cf := browserFormAt(t, page, "/submit")
	browserField(t, &cf, "choice", "yes")
	page = browserPost(t, k, k.Client, cf, http.StatusUnprocessableEntity)
	if !strings.Contains(page, "Tell us more (required)") {
		t.Fatal("condition did not reveal required screen")
	}
	cf = browserFormAt(t, page, "/submit")
	browserField(t, &cf, "situation", "A synthetic situation for staff to review.")
	browserPost(t, k, k.Client, cf, http.StatusOK)
	home := browserGet(t, k, coretest.Staff, "/home", "")
	if !strings.Contains(home, "Staff should review these details.") || !strings.Contains(home, "General firm review") || !strings.Contains(home, "/matter/answers/"+send) {
		t.Fatal("flagged list omitted its details or answers link")
	}
	if k.moduleCount(`SELECT count(*) FROM triage_maps WHERE option_value='something_else' AND form_version_id=(SELECT form_version_id FROM form_sends LIMIT 1)`) != 1 {
		t.Fatal("editor lost triage map")
	}
	// The same submitted send remains editable with its saved version and audit.
	page = browserGet(t, k, coretest.ClientRole, "/client/questionnaire", "")
	cf = browserFormAt(t, page, "/submit")
	browserField(t, &cf, "situation", "Updated after submission.")
	browserPost(t, k, k.Client, cf, http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM answer_edits WHERE editor_role='flag'`) != 1 {
		t.Fatal("resubmission repeated a flag")
	}
}

func TestFormsOpenAPISchemas(t *testing.T) {
	k := installed(t)
	doc := k.moduleDoc()
	paths := doc["paths"].(map[string]any)
	for _, path := range []string{"/api/forms", "/api/forms/{id}", "/api/forms/{id}/versions", "/api/forms/{id}/copy", "/api/forms/{id}/archive", "/api/forms/{id}/preview", "/api/sends", "/api/matters/{matter_id}/questionnaires", "/api/sends/{id}", "/api/sends/{id}/submit", "/api/sends/{id}/autosave", "/api/sends/{id}/answers/{question_id}", "/api/home"} {
		for method, raw := range paths[path].(map[string]any) {
			op := raw.(map[string]any)
			if method == "post" {
				body, ok := op["requestBody"].(map[string]any)
				if !ok || body["content"] == nil {
					t.Fatalf("no request schema for %s %s", method, path)
				}
			}
			responses := op["responses"].(map[string]any)
			status := "200"
			if method == "post" && (path == "/api/forms/{id}/copy" || path == "/api/forms/{id}/versions") {
				status = "201"
			}
			if response, ok := responses[status].(map[string]any); !ok || response["content"] == nil {
				t.Fatalf("no response schema for %s %s", method, path)
			}
		}
	}
	op := paths["/api/sends"].(map[string]any)["post"].(map[string]any)
	found := false
	for _, p := range op["parameters"].([]any) {
		if p.(map[string]any)["name"] == "Idempotency-Key" {
			found = true
		}
	}
	if !found {
		t.Fatal("send idempotency header is not documented")
	}
}

func TestFormsBrowserDocumentUpload(t *testing.T) {
	k := installed(t)
	k.firm()
	page := browserGet(t, k, coretest.Staff, "/matter/send?matter_id="+k.Open, k.Open)
	browserPost(t, k, k.Staff, browserFormAt(t, page, "/api/sends"), http.StatusOK)
	page = browserGet(t, k, coretest.ClientRole, "/client/questionnaire", "")
	f := browserFormAt(t, page, "/submit")
	match := regexp.MustCompile(`data-upload="([^"]+)"`).FindStringSubmatch(page)
	if len(match) != 2 {
		t.Fatal("client page omitted upload action")
	}
	action := html.UnescapeString(match[1])
	match = regexp.MustCompile(`data-field-file="([^"]+)"`).FindStringSubmatch(page)
	if len(match) != 2 {
		t.Fatal("client page omitted file control")
	}
	question := html.UnescapeString(match[1])
	upload := func(data []byte, want int) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		for _, key := range []string{"context", "csrf"} {
			if f.fields.Get(key) == "" {
				t.Fatalf("upload missing rendered %s", key)
			}
			_ = writer.WriteField(key, f.fields.Get(key))
		}
		_ = writer.WriteField("question_id", question)
		part, err := writer.CreatePart(textproto.MIMEHeader{"Content-Disposition": []string{fmt.Sprintf(`form-data; name="file"; filename="sample.pdf"`)}, "Content-Type": []string{"application/pdf"}})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(data)
		_ = writer.Close()
		req, _ := http.NewRequest(http.MethodPost, k.URL+action, &buf)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Set("X-CSRF-Token", f.fields.Get("csrf"))
		resp, err := k.Client.HTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("rendered upload: %d: %s", resp.StatusCode, body)
		}
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := k.Count(`SELECT count(*) FROM core.files WHERE matter_id=$1`, k.Open)
	upload([]byte("MZnot-a-pdf"), http.StatusUnprocessableEntity)
	if k.Count(`SELECT count(*) FROM core.files WHERE matter_id=$1`, k.Open) != before {
		t.Fatal("disguised executable was saved")
	}
	result := upload([]byte("%PDF-1.4\n%%EOF\n"), http.StatusCreated)
	page = browserGet(t, k, coretest.ClientRole, "/client/questionnaire", "")
	if !strings.Contains(page, "sample.pdf") {
		t.Fatalf("uploaded document has no name: %s", page)
	}
	match = regexp.MustCompile(`data-delete-upload="([^"]+)"`).FindStringSubmatch(page)
	if len(match) != 2 {
		t.Fatal("client cannot delete their document")
	}
	f = browserFormAt(t, page, "/submit")
	req, _ := http.NewRequest(http.MethodDelete, k.URL+html.UnescapeString(match[1]), nil)
	req.Header.Set("X-Togavsu-Context-Token", f.fields.Get("context"))
	req.Header.Set("X-CSRF-Token", f.fields.Get("csrf"))
	resp, err := k.Client.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rendered document delete: %d %s", resp.StatusCode, body)
	}
	if k.moduleCount(`SELECT count(*) FROM answers WHERE value_json LIKE $1`, "%"+result["file_id"].(string)+"%") != 0 {
		t.Fatal("deleting the document kept its answer")
	}
}

func TestFormsBrowserMakesPortalAccess(t *testing.T) {
	k := installed(t)
	k.firm()
	contact := k.person("Avery", "Sample", k.email("questionnaire"), k.phone())
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": k.Open, "contact_id": contact, "role": "client"})
	if k.Admin.Do("GET", "/api/v1/client-access?contact_id="+contact, nil).Code != http.StatusNotFound {
		t.Fatal("fixture already has portal access")
	}
	page := browserGet(t, k, coretest.Staff, "/matter/send?matter_id="+k.Open, k.Open)
	f := browserFormAt(t, page, "/api/sends")
	browserField(t, &f, "contact_id", contact)
	page = browserPost(t, k, k.Staff, f, http.StatusOK)
	if !strings.Contains(page, "Portal access was made") || !strings.Contains(page, "An email with the portal link was sent") {
		t.Fatalf("portal send result: %s", page)
	}
	access := k.Admin.Must(http.StatusOK, "GET", "/api/v1/client-access?contact_id="+contact, nil)
	if access.JSON["active"] != true {
		t.Fatal("questionnaire recipient cannot sign in")
	}
	user := access.JSON["user_id"].(string)
	before := len(k.Mail.Messages())
	browserPost(t, k, k.Staff, f, http.StatusOK)
	if k.Admin.Must(http.StatusOK, "GET", "/api/v1/client-access?contact_id="+contact, nil).JSON["user_id"] != user || len(k.Mail.Messages()) != before {
		t.Fatal("send replay repeated the portal grant or email")
	}
}
