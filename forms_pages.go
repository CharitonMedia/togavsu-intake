package intake

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func questionnaireCSRF(r *http.Request) string {
	if token := r.Header.Get(modulekit.FrameSessionCSRFHeader); token != "" {
		return token
	}
	if r.Form != nil {
		return r.FormValue("csrf")
	}
	return ""
}

func (s *Server) formPageData(r *http.Request, v viewer, title string) map[string]any {
	return map[string]any{"Title": title, "Context": v.Token, "CSRF": questionnaireCSRF(r), "Admin": v.admin(), "Message": r.URL.Query().Get("message")}
}

func (s *Server) matterQuestionnairesPage(w http.ResponseWriter, r *http.Request, v viewer) {
	id := firstNonEmpty(r.URL.Query().Get("matter_id"), v.MatterID)
	if err := s.matterVisible(r.Context(), v.Token, id); err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.listSends(r.Context(), id, v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	d := s.formPageData(r, v, "Questionnaires")
	d["MatterID"] = id
	d["Sends"] = rows
	d["Key"] = newID()
	outstanding, err := s.openDetails(r.Context(), id, "")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(outstanding) > zero {
		d["Outstanding"] = detailsView(outstanding, s.location(r.Context(), v.Token))
	}
	var matter coreMatter
	if err := s.call(r.Context(), http.MethodGet, "/api/v1/matters/"+url.PathEscape(id), v.Token, nil, &matter); err != nil {
		s.fail(w, r, err)
		return
	}
	d["Matter"] = strings.TrimSpace(matter.Number + " " + matter.Name)
	s.renderScreen(w, r, v, http.StatusOK, "matter_q", layoutQuestionnaires, r.URL.Path, d, false)
}

func (s *Server) sendPage(w http.ResponseWriter, r *http.Request, v viewer) {
	id := firstNonEmpty(r.URL.Query().Get("matter_id"), v.MatterID)
	s.renderSendPage(w, r, v, id, nil, "", http.StatusOK)
}

func (s *Server) renderSendPage(w http.ResponseWriter, r *http.Request, v viewer, id string, posted map[string]any, problem string, status int) {
	if err := s.matterVisible(r.Context(), v.Token, id); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.ensureSeed(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	fs, err := s.formList(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	parties, err := s.listParties(r.Context(), v.Token, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	clients := []map[string]string{}
	for _, p := range parties {
		if p.Role != "client" {
			continue
		}
		var c coreContact
		if err := s.call(r.Context(), http.MethodGet, "/api/v1/contacts/"+url.PathEscape(p.ContactID), v.Token, nil, &c); err != nil {
			s.fail(w, r, err)
			return
		}
		clients = append(clients, map[string]string{"id": c.ID, "name": c.label()})
	}
	d := s.formPageData(r, v, "Send questionnaire")
	d["MatterID"] = id
	activeForms := []map[string]any{}
	for _, form := range fs {
		if form["archived"] != true {
			activeForms = append(activeForms, form)
		}
	}
	d["Forms"] = activeForms
	d["Clients"] = clients
	d["Problem"] = problem
	d["Key"] = newID()
	if posted != nil {
		d["Key"] = str(posted, "idempotency_key")
		d["FormID"] = str(posted, "form_id")
		d["ContactID"] = str(posted, "contact_id")
		d["Duplicate"] = status == http.StatusConflict
	}
	s.render(w, status, "send", d)
}

func (s *Server) formsPage(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.ensureSeed(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.formList(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	d := s.formPageData(r, v, "Intake forms")
	d["Forms"] = rows
	if v.admin() {
		settings, err := s.settings(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		d["Settings"] = settings
	}
	if d["Online"], err = s.onlineForms(r.Context()); err == nil {
		d["Choices"], err = s.choiceSetup(r.Context())
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if d["ReviewAreas"], err = s.reviewSetup(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	d["ReviewText"] = map[string]string{"intro": reviewIntro, "received": reviewReceived, "arrival": reviewArrival, "invitation": reviewInvitation, "decline": reviewDecline, "decline_subject": declineSubject, "help_title": helpTitle}
	// The fresh general questionnaire is also available for firms to inspect before copying.
	d["Seed"] = template.HTML(renderDef(SeedForm(), forms.AudienceStaff))
	s.renderScreen(w, r, v, http.StatusOK, "forms", layoutForms, r.URL.Path, d, false)
}

func (s *Server) newFormPage(w http.ResponseWriter, r *http.Request, v viewer) {
	def := forms.Form{ID: newID(), Title: "New intake form", Tracks: []forms.Track{{ID: "general", Title: "General", Screens: []forms.Screen{{ID: "about", Title: "About you", Fields: []forms.Field{{ID: "name", Type: forms.TypeText, Label: "Name"}}}}}}}
	s.renderEditor(w, r, v, "", zero, def, map[string][]string{}, []disqRule{}, "", http.StatusOK)
}

func (s *Server) formPage(w http.ResponseWriter, r *http.Request, v viewer) {
	h, ver, err := s.formHead(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	def, err := parseDefinition(ver.Definition)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	triage, rules, err := s.formRules(r.Context(), ver.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderEditor(w, r, v, h.ID, ver.Number, def, triage, rules, "", http.StatusOK)
}

func (s *Server) previewPage(w http.ResponseWriter, r *http.Request, v viewer) {
	_, ver, err := s.formHead(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	def, err := parseDefinition(ver.Definition)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	aud := forms.Audience(firstNonEmpty(r.URL.Query().Get("audience"), "staff"))
	if aud != forms.AudienceStaff && aud != forms.AudienceClient && aud != forms.AudiencePublic {
		s.fail(w, r, unprocessable("Choose staff, client or public for the preview.", nil))
		return
	}
	d := s.formPageData(r, v, "Preview: "+def.Title)
	d["Audience"] = aud
	d["Body"] = template.HTML(renderDef(def, aud))
	s.render(w, http.StatusOK, "preview", d)
}

func renderDef(def forms.Form, aud forms.Audience) string {
	var b bytes.Buffer
	for _, t := range def.Tracks {
		if !forms.Eval(t.When, nil) {
			continue
		}
		for _, sc := range t.Screens {
			if !forms.Eval(sc.When, nil) {
				continue
			}
			_ = forms.RenderScreen(&b, sc, nil, aud, forms.RenderOptions{})
		}
	}
	return b.String()
}

func (s *Server) answersPage(w http.ResponseWriter, r *http.Request, v viewer) {
	id := r.PathValue("id")
	view, err := s.sendView(r.Context(), id, v, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	def, _, err := s.sendForm(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ans, err := s.loadAnswers(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	d := s.formPageData(r, v, def.Title)
	d["Send"] = view
	shown := s.openMasked(r.Context(), def, ans)
	var sections []map[string]any
	seenScreens := map[string]bool{}
	for _, t := range def.Tracks {
		for _, sc := range t.Screens {
			if seenScreens[sc.ID] {
				continue
			}
			seenScreens[sc.ID] = true
			fields := []map[string]any{}
			for _, f := range sc.Fields {
				if f.Type == forms.TypeHidden {
					continue
				}
				a := ans.Get(f.ID)
				text := answerText(f, a)
				full := ""
				if plain, ok := shown[f.ID]; ok && f.Type == forms.TypeMasked {
					text, full = maskedSSN(plain), plain
				}
				// Reuse the forms kit for a typed edit control, including repeating groups.
				var b bytes.Buffer
				_ = forms.RenderScreen(&b, forms.Screen{Fields: []forms.Field{f}}, ans, forms.AudienceStaff, forms.RenderOptions{})
				fields = append(fields, map[string]any{"ID": f.ID, "Label": f.Label, "Value": text, "Full": full, "Control": template.HTML(strings.ReplaceAll(b.String(), `<p class="tv-file-name">`+html.EscapeString(a.StringValue())+`</p>`, `<p class="tv-file-name">Uploaded document</p>`))})
			}
			sections = append(sections, map[string]any{"Title": sc.Title, "Fields": fields})
		}
	}
	d["Sections"] = sections
	d["Repeat"] = template.JS(forms.RepeatingJS)
	d["Unknown"] = template.JS(forms.UnknownToggleJS)
	s.renderScreen(w, r, v, http.StatusOK, "answers", layoutAnswers, r.URL.Path, d, false)
}

func answerText(f forms.Field, a forms.Answer) string {
	if a.Unknown {
		return "I don't know"
	}
	if a.Empty() {
		return "No answer"
	}
	if f.Type == forms.TypeMasked {
		return "***-**-****"
	}
	if f.Type == forms.TypeBoolean {
		if a.BoolValue() {
			return "Yes"
		}
		return "No"
	}
	switch f.Type {
	case forms.TypeSelect, forms.TypeRadio:
		for _, o := range f.Options {
			if o.Value == a.StringValue() {
				return firstNonEmpty(o.Label, o.Value)
			}
		}
	case forms.TypeMultiSelect:
		labels := []string{}
		for _, value := range a.StringsValue() {
			label := value
			for _, o := range f.Options {
				if o.Value == value {
					label = firstNonEmpty(o.Label, o.Value)
				}
			}
			labels = append(labels, label)
		}
		return strings.Join(labels, ", ")
	case forms.TypeAddress:
		addr := a.AddressValue()
		parts := []string{}
		for _, part := range []string{addr.Line1, addr.Line2, addr.City, addr.State, addr.Postal, addr.Country} {
			if part != "" {
				parts = append(parts, part)
			}
		}
		return strings.Join(parts, ", ")
	case forms.TypeRepeating:
		rows := []string{}
		for i, row := range a.RowsValue() {
			values := []string{}
			for _, child := range f.Fields {
				if child.Type == forms.TypeHidden {
					continue
				}
				values = append(values, child.Label+": "+answerText(child, row[child.ID]))
			}
			rows = append(rows, fmt.Sprintf("%d. %s", i+one, strings.Join(values, "; ")))
		}
		return strings.Join(rows, "\n")
	case forms.TypeFile:
		return "Uploaded document"
	}
	if v, ok := a.Value.(string); ok {
		return v
	}
	b, _ := json.MarshalIndent(a.Value, "", "  ")
	return string(b)
}

// Without a matter in the portal slot, choose only among sends the client can access.
func (s *Server) clientQuestionnairePage(w http.ResponseWriter, r *http.Request, v viewer) {
	if id := r.URL.Query().Get("send_id"); id != "" {
		s.renderClientSend(w, r, v, id, nil, nil, "", http.StatusOK)
		return
	}
	ctx, sends, err := s.openSends(r.Context(), v, firstNonEmpty(r.URL.Query().Get("matter_id"), v.MatterID))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	r = r.WithContext(ctx)
	if len(sends) == one {
		s.renderClientSend(w, r, v, sends[zero]["id"].(string), nil, nil, "", http.StatusOK)
		return
	}
	// A client sent here for one matter goes straight to the one questionnaire that still
	// waits for answers there. The menu's page, with no matter, lists every one.
	if firstNonEmpty(r.URL.Query().Get("matter_id"), v.MatterID) != "" {
		waiting := []string{}
		for _, send := range sends {
			if send["state"] == "sent" {
				waiting = append(waiting, send["id"].(string))
			}
		}
		if len(waiting) == one {
			s.renderClientSend(w, r, v, waiting[zero], nil, nil, "", http.StatusOK)
			return
		}
	}
	d := s.formPageData(r, v, "Intake questionnaires")
	d["Sends"], d["InPortal"] = sends, s.publicFirmDetails(r.Context())
	s.offerAnotherVisit(r.Context(), v, d)
	s.render(w, http.StatusOK, "client_sends", d)
}

func (s *Server) renderClientSend(w http.ResponseWriter, r *http.Request, v viewer, id string, ans forms.Answers, issues forms.Issues, message string, status int) {
	if err := s.sendAccess(r.Context(), v, id); err != nil {
		s.fail(w, r, err)
		return
	}
	def, _, err := s.sendForm(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	choosing, err := s.portalChoices(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(choosing) > zero {
		words := s.clientWords(r.Context(), nil)
		d := s.formPageData(r, v, words["pick_title"])
		d["W"], d["Choosing"], d["SendID"], d["InPortal"] = words, choosing, id, s.publicFirmDetails(r.Context())
		s.render(w, status, "client_pick", d)
		return
	}
	var state, matterID, contactID, at string
	if err := s.c.DB.QueryRowContext(r.Context(), `SELECT state, matter_id, contact_id, COALESCE((SELECT at_screen FROM form_send_places WHERE send_id=form_sends.id),'') FROM form_sends WHERE id=$1`, id).Scan(&state, &matterID, &contactID, &at); err != nil {
		s.fail(w, r, err)
		return
	}
	if ans == nil {
		ans, err = s.loadAnswers(r.Context(), id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if _, p, err := s.bookedOnline(r.Context(), id); err == nil && state == "sent" {
			fillKnownAnswers(def, ans, p)
		}
	}
	errors := map[string]string{}
	for _, issue := range issues {
		msg := issue.Message
		if issue.Code == "required" {
			msg = "Please answer this question."
		}
		errors[issue.Field] = msg
	}
	var b strings.Builder
	esc := html.EscapeString
	fmt.Fprintf(&b, `<form class="tv-form" id="questionnaire-form" method="post" action="%s/api/sends/%s/submit" hx-post="%s/api/sends/%s/autosave" hx-trigger="change" hx-include="this" hx-swap="none" data-audience="client" data-steps="" data-at="%s" data-upload="%s/api/sends/%s/uploads" novalidate>`, Prefix, esc(id), Prefix, esc(id), esc(at), Prefix, esc(id))
	fmt.Fprintf(&b, `<input type="hidden" name="context" value="%s"><input type="hidden" name="csrf" value="%s"><input type="hidden" name="send_id" value="%s"><input type="hidden" name="_return" value="/client/questionnaire?send_id=%s">`, esc(v.Token), esc(questionnaireCSRF(r)), esc(id), esc(id))
	for _, section := range askedSections(def, ans) {
		sc := markRequired(section.Screen)
		drawn, err := renderAsked(sc, ans, forms.AudienceClient, forms.RenderOptions{Errors: errors})
		if err != nil {
			s.fail(w, r, err)
			return
		}
		markup := requiredControls(drawn, sc, ans)
		for _, field := range displayedFiles(sc.Fields, ans, "") {
			{
				ref := field.Ref
				if ref != "" {
					var file struct {
						Filename string `json:"filename"`
						Name     string `json:"name"`
					}
					if err := s.call(r.Context(), http.MethodGet, "/api/v1/files/"+url.PathEscape(ref), v.Token, nil, &file); err == nil {
						name := firstNonEmpty(file.Filename, file.Name, "Uploaded document")
						markup = strings.ReplaceAll(markup, `<p class="tv-file-name">`+html.EscapeString(ref)+`</p>`, `<p class="tv-file-name">`+html.EscapeString(name)+`</p>`)
					} else {
						markup = strings.ReplaceAll(markup, `<p class="tv-file-name">`+html.EscapeString(ref)+`</p>`, `<p class="tv-file-name">Uploaded document</p>`)
					}
					var uploadID string
					err := s.c.DB.QueryRowContext(r.Context(), `SELECT id FROM uploads WHERE send_id=$1 AND file_id=$2 AND created_by=$3`, id, ref, v.UserID).Scan(&uploadID)
					if err == nil {
						markup = strings.Replace(markup, `data-field-file="`+html.EscapeString(field.ID)+`"`, `data-delete-upload="`+Prefix+`/api/sends/`+html.EscapeString(id)+`/uploads/`+html.EscapeString(uploadID)+`" data-field-file="`+html.EscapeString(field.ID)+`"`, one)
					}
				}
			}
		}
		if markup, err = section.wrap(markup, ans); err != nil {
			s.fail(w, r, err)
			return
		}
		b.WriteString(markup)
	}
	b.WriteString(stepNav)
	if state != "closed" {
		b.WriteString(`<div data-last><button type="submit">Submit questionnaire</button></div>`)
	} else {
		b.WriteString(`<p data-last>This questionnaire is closed.</p>`)
	}
	b.WriteString(`</form>`)
	d := s.formPageData(r, v, def.Title)
	s.offerAnotherVisit(r.Context(), v, d)
	conditionKeys, needed := []string{}, false
	var visitCondition func(*forms.Condition)
	visitCondition = func(c *forms.Condition) {
		if c == nil {
			return
		}
		if c.Field != "" {
			conditionKeys = append(conditionKeys, c.Field)
		}
		for i := range c.All {
			visitCondition(&c.All[i])
		}
		for i := range c.Any {
			visitCondition(&c.Any[i])
		}
	}
	var visitFields func([]forms.Field)
	visitFields = func(fs []forms.Field) {
		for _, f := range fs {
			needed = needed || f.Required
			visitCondition(f.When)
			visitFields(f.Fields)
		}
	}
	for _, t := range def.Tracks {
		visitCondition(t.When)
		for _, sc := range t.Screens {
			visitCondition(sc.When)
			visitFields(sc.Fields)
		}
	}
	conditionJSON, _ := json.Marshal(conditionKeys)
	markup := strings.Replace(b.String(), `data-audience="client"`, `data-audience="client" data-condition-fields="`+html.EscapeString(string(conditionJSON))+`"`, one)
	d["Body"] = template.HTML(markup)
	requests, err := s.openDetails(r.Context(), matterID, contactID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(requests) > zero {
		d["Requests"] = detailsView(requests, s.location(r.Context(), v.Token))
	}
	d["Problem"] = ""
	if len(issues) > zero {
		d["Problem"] = "Please answer the questions marked below."
	}
	d["Message"] = message
	d["Offline"] = template.JS(forms.OfflineQueueJS)
	d["Repeat"] = template.JS(forms.RepeatingJS)
	d["Unknown"] = template.JS(forms.UnknownToggleJS)
	d["SendID"], d["Needed"], d["InPortal"] = id, needed, s.publicFirmDetails(r.Context())
	s.render(w, status, "client_q", d)
}

func markRequired(sc forms.Screen) forms.Screen {
	sc.Fields = append([]forms.Field(nil), sc.Fields...)
	for i, f := range sc.Fields {
		if f.Required {
			sc.Fields[i].Label = f.Label + " (required)"
		}
		if f.Type == forms.TypeRepeating {
			sc.Fields[i].Fields = markRequired(forms.Screen{Fields: f.Fields}).Fields
		}
	}
	return sc
}

func (s *Server) formList(ctx context.Context) ([]map[string]any, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT f.id,f.title,f.created_at,f.updated_at,a.archived_at,v.version_number FROM forms f JOIN LATERAL (SELECT version_number FROM form_versions WHERE form_id=f.id ORDER BY version_number DESC LIMIT 1) v ON true LEFT JOIN form_archives a ON a.form_id=f.id ORDER BY f.title`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, title string
		var created, updated sql.NullTime
		var archived sql.NullTime
		var n int
		if err := rows.Scan(&id, &title, &created, &updated, &archived, &n); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "title": title, "version": n, "created_at": created.Time.Format("2006-01-02"), "updated_at": updated.Time.Format("2006-01-02"), "archived": archived.Valid})
	}
	return out, rows.Err()
}

// Required controls are marked for browsers and assistive technology; server
// validation still returns the field's plain-language error beside its control.
func requiredControls(markup string, sc forms.Screen, answers forms.Answers) string {
	names := map[string]bool{}
	var visit func([]forms.Field, forms.Answers, string)
	visit = func(fields []forms.Field, ans forms.Answers, prefix string) {
		for _, f := range fields {
			name := prefix + f.ID
			if f.Required {
				switch f.Type {
				case forms.TypeAddress:
					for _, part := range []string{"line1", "city", "state", "postal"} {
						names[name+"."+part] = true
					}
				case forms.TypeReadOnly, forms.TypeHidden, forms.TypeRepeating:
				default:
					names[name] = true
				}
			}
			if f.Type == forms.TypeRepeating {
				for i, row := range ans.Get(f.ID).RowsValue() {
					visit(f.Fields, forms.Answers(row), fmt.Sprintf("%s[%d].", name, i))
				}
			}
		}
	}
	visit(sc.Fields, answers, "")
	controls := regexp.MustCompile(`<(?:input|select|textarea)\b[^>]*>`)
	return controls.ReplaceAllStringFunc(markup, func(tag string) string {
		if strings.Contains(tag, `type="hidden"`) {
			return tag
		}
		for name := range names {
			if strings.Contains(tag, `name="`+html.EscapeString(name)+`"`) {
				return strings.TrimSuffix(tag, ">") + ` required aria-required="true">`
			}
		}
		return tag
	})
}

// openSends lists the questionnaires that are not closed and that v can open, newest
// first, on one matter or all. A client sees only sends to their own contact. The
// returned context carries the client's identity for later send reads.
func (s *Server) openSends(ctx context.Context, v viewer, matter string) (context.Context, []map[string]any, error) {
	contact := ""
	if v.client() && !v.firm() {
		me, err := s.currentClient(ctx, v)
		if err != nil {
			return ctx, nil, err
		}
		contact = me.Contact
		ctx = context.WithValue(ctx, clientIdentityKey{}, me)
	}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT id FROM form_sends WHERE state <> 'closed' AND ($1='' OR matter_id=$1) AND ($2='' OR contact_id=$2) ORDER BY created_at DESC`, matter, contact)
	if err != nil {
		return ctx, nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return ctx, nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return ctx, nil, err
	}
	sends := []map[string]any{}
	for _, id := range ids {
		view, err := s.sendView(ctx, id, v, false)
		if err == nil {
			sends = append(sends, view)
		} else if status, _ := statusOf(err); status != http.StatusNotFound {
			return ctx, nil, err
		}
	}
	return ctx, sends, nil
}

func (s *Server) openSendsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	_, sends, err := s.openSends(r.Context(), v, firstNonEmpty(r.URL.Query().Get("matter_id"), v.MatterID))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": sends})
}
