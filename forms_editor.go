package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func (s *Server) formRules(ctx context.Context, version string) (map[string][]string, []disqRule, error) {
	triage := map[string][]string{}
	rules := []disqRule{}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT option_value,track_ids_json FROM triage_maps WHERE form_version_id=$1 ORDER BY option_value`, version)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var opt, raw string
		if err := rows.Scan(&opt, &raw); err != nil {
			rows.Close()
			return nil, nil, err
		}
		var ids []string
		if err := json.Unmarshal([]byte(raw), &ids); err != nil {
			rows.Close()
			return nil, nil, err
		}
		triage[opt] = ids
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	rows, err = s.c.DB.QueryContext(ctx, `SELECT field_id,op,value_json,message FROM disqualifier_rules WHERE form_version_id=$1 ORDER BY id`, version)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rule disqRule
		var raw string
		if err := rows.Scan(&rule.FieldID, &rule.Op, &raw, &rule.Message); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal([]byte(raw), &rule.Value); err != nil {
			return nil, nil, err
		}
		rules = append(rules, rule)
	}
	return triage, rules, rows.Err()
}

type editorDraft struct {
	Definition forms.Form          `json:"definition"`
	Triage     map[string][]string `json:"triage_maps"`
	Rules      []disqRule          `json:"disqualifiers"`
}

func (s *Server) renderEditor(w http.ResponseWriter, r *http.Request, v viewer, id string, version int, def forms.Form, triage map[string][]string, rules []disqRule, problem string, status int) {
	d := s.formPageData(r, v, def.Title)
	d["ID"] = id
	d["Version"] = version
	d["Problem"] = problem
	d["Key"] = firstNonEmpty(r.FormValue("idempotency_key"), newID())
	d["CopyKey"] = newID()
	draft := editorDraft{def, triage, rules}
	raw, _ := json.Marshal(draft)
	d["Draft"] = string(raw)
	var b strings.Builder
	editInput(&b, "Form name", "definition.title", def.Title)
	// Stable keys are editable, while every add command supplies a fresh key.
	editInput(&b, "Form key", "definition.id", def.ID)
	for ti, t := range def.Tracks {
		p := fmt.Sprintf("definition.tracks.%d", ti)
		fmt.Fprintf(&b, "<fieldset><legend>Track: %s</legend>", html.EscapeString(t.Title))
		editInput(&b, "Track name", p+".title", t.Title)
		editInput(&b, "Track key", p+".id", t.ID)
		editCondition(&b, p, t.When)
		for si, sc := range t.Screens {
			sp := fmt.Sprintf("%s.screens.%d", p, si)
			fmt.Fprintf(&b, "<fieldset><legend>Screen: %s</legend>", html.EscapeString(sc.Title))
			editInput(&b, "Screen name", sp+".title", sc.Title)
			editInput(&b, "Screen key", sp+".id", sc.ID)
			editCondition(&b, sp, sc.When)
			editFields(&b, sp+".fields", sc.Fields)
			editButton(&b, "Add field", "add:"+sp+".fields")
			editButton(&b, "Remove screen", "remove:"+sp)
			b.WriteString("</fieldset>")
		}
		editButton(&b, "Add screen", "add:"+p+".screens")
		editButton(&b, "Remove track", "remove:"+p)
		b.WriteString("</fieldset>")
	}
	editButton(&b, "Add track", "add:definition.tracks")
	b.WriteString(`<fieldset><legend>Triage map</legend><p>A situation choice selects one or more tracks. Separate track keys with commas.</p>`)
	// Arrays of editable rows preserve names and permit renaming options without stale maps.
	i := zero
	for opt, ids := range triage {
		p := fmt.Sprintf("triage.%d", i)
		editInput(&b, "Situation choice", p+".option", opt)
		editInput(&b, "Track keys", p+".tracks", strings.Join(ids, ", "))
		i++
	}
	editInput(&b, "New situation choice", "triage.new.option", "")
	editInput(&b, "Track keys for new choice", "triage.new.tracks", "")
	b.WriteString("</fieldset>")
	b.WriteString(`<fieldset><legend>Disqualifier rules</legend><p>Rules flag answers for staff. They never prevent a client from submitting.</p>`)
	for i, rule := range rules {
		p := fmt.Sprintf("disqualifiers.%d", i)
		b.WriteString("<fieldset><legend>Flag rule</legend>")
		editInput(&b, "Question key", p+".field_id", rule.FieldID)
		editSelect(&b, "Comparison", p+".op", rule.Op, conditionOps)
		editInput(&b, "Answer to compare", p+".value", scalarText(rule.Value))
		editInput(&b, "Message for staff", p+".message", rule.Message)
		editButton(&b, "Remove rule", "remove:"+p)
		b.WriteString("</fieldset>")
	}
	editButton(&b, "Add rule", "add:disqualifiers")
	b.WriteString("</fieldset>")
	d["Editor"] = template.HTML(strings.ReplaceAll(b.String(), `name="edit.triage.`, `name="triage.`))
	d["Preview"] = template.HTML(renderDef(def, forms.AudienceStaff))
	back := "/forms/new"
	if id != "" {
		back = "/forms/" + id
	}
	s.renderScreen(w, r, v, status, "form", layoutForm, back, d, false)
}

var conditionOps = []string{"eq", "neq", "in", "exists", "notExists", "gt", "lt", "gte", "lte", "countEq", "countNeq", "countGt", "countLt", "countGte", "countLte"}

func scalarText(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}
func editInput(b *strings.Builder, label, key, value string) {
	fmt.Fprintf(b, `<label>%s <input name="edit.%s" value="%s"></label>`, html.EscapeString(label), html.EscapeString(key), html.EscapeString(value))
}
func editCheck(b *strings.Builder, label, key string, on bool) {
	checked := ""
	if on {
		checked = " checked"
	}
	fmt.Fprintf(b, `<input type="hidden" name="edit.%s" value="false"><label><input type="checkbox" name="edit.%s" value="true"%s> %s</label>`, html.EscapeString(key), html.EscapeString(key), checked, html.EscapeString(label))
}
func editSelect(b *strings.Builder, label, key, value string, choices []string) {
	fmt.Fprintf(b, `<label>%s <select name="edit.%s">`, html.EscapeString(label), html.EscapeString(key))
	for _, c := range choices {
		sel := ""
		if c == value {
			sel = " selected"
		}
		fmt.Fprintf(b, `<option value="%s"%s>%s</option>`, html.EscapeString(c), sel, html.EscapeString(c))
	}
	b.WriteString("</select></label>")
}
func editButton(b *strings.Builder, label, action string) {
	fmt.Fprintf(b, `<button type="submit" name="editor_action" value="%s">%s</button>`, html.EscapeString(action), html.EscapeString(label))
}
func editCondition(b *strings.Builder, p string, c *forms.Condition) {
	editConditionAt(b, p+".when", c)
}
func editConditionAt(b *strings.Builder, p string, c *forms.Condition) {
	b.WriteString(`<details><summary>Show when</summary>`)
	if c == nil {
		c = &forms.Condition{}
	}
	editInput(b, "Question key (blank means always)", p+".field", c.Field)
	editSelect(b, "Comparison", p+".op", string(c.Op), conditionOps)
	editInput(b, "Answer to compare", p+".value", scalarText(c.Value))
	for _, group := range []struct {
		name  string
		items []forms.Condition
	}{{"all", c.All}, {"any", c.Any}} {
		for i, item := range group.items {
			editConditionAt(b, fmt.Sprintf("%s.%s.%d", p, group.name, i), &item)
		}
	}
	editButton(b, "Add all condition", "add:"+p+".all")
	editButton(b, "Add any condition", "add:"+p+".any")
	if _, err := strconv.Atoi(p[strings.LastIndex(p, ".")+one:]); err == nil {
		editButton(b, "Remove condition", "remove:"+p)
	}
	b.WriteString("</details>")
}
func editFields(b *strings.Builder, p string, fs []forms.Field) {
	types := []string{}
	for _, t := range forms.AllFieldTypes {
		types = append(types, string(t))
	}
	for i, f := range fs {
		fp := fmt.Sprintf("%s.%d", p, i)
		fmt.Fprintf(b, "<fieldset><legend>Question: %s</legend>", html.EscapeString(f.Label))
		editInput(b, "Question", fp+".label", f.Label)
		editInput(b, "Question key", fp+".id", f.ID)
		editSelect(b, "Field type", fp+".type", string(f.Type), types)
		editCheck(b, "Required", fp+".required", f.Required)
		editCheck(b, "Allow I don't know", fp+".allow_unknown", f.AllowUnknown)
		editInput(b, "Help text", fp+".help", f.Help)
		editInput(b, "Placeholder", fp+".placeholder", f.Placeholder)
		// Options use a textarea with one value and label per line.
		opts := []string{}
		for _, o := range f.Options {
			opts = append(opts, o.Value+" | "+o.Label)
		}
		fmt.Fprintf(b, `<label>Options (one value | label per line)<textarea name="options.%s">%s</textarea></label>`, html.EscapeString(fp), html.EscapeString(strings.Join(opts, "\n")))
		editCondition(b, fp, f.When)
		b.WriteString(`<details><summary>More field settings</summary>`)
		editInput(b, "Visible to (staff, client, public; blank means all)", fp+".audiences", joinAudiences(f.Audiences))
		editInput(b, "Minimum", fp+".min", numberText(f.Min))
		editInput(b, "Maximum", fp+".max", numberText(f.Max))
		editInput(b, "Earliest date", fp+".min_date", f.MinDate)
		editInput(b, "Latest date", fp+".max_date", f.MaxDate)
		editInput(b, "Pattern", fp+".pattern", f.Pattern)
		editInput(b, "Fixed or default text", fp+".value", f.Value)
		b.WriteString("</details>")
		editFields(b, fp+".fields", f.Fields)
		editButton(b, "Add repeating question", "add:"+fp+".fields")
		editButton(b, "Remove question", "remove:"+fp)
		b.WriteString("</fieldset>")
	}
}
func joinAudiences(xs []forms.Audience) string {
	ss := []string{}
	for _, x := range xs {
		ss = append(ss, string(x))
	}
	return strings.Join(ss, ", ")
}
func numberText(n *float64) string {
	if n == nil {
		return ""
	}
	return strconv.FormatFloat(*n, 'f', -one, float64Bits)
}

// A browser posts the stored draft plus each displayed control. Add/remove commands
// return an unsaved draft. Only the save command creates a version.
func decodeEditor(r *http.Request) ([]byte, string, error) {
	if err := r.ParseForm(); err != nil {
		return nil, "", err
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(r.FormValue("draft")), &root); err != nil {
		return nil, "", unprocessable("The form draft could not be read. Open the form again.", nil)
	}
	for key, vs := range r.PostForm {
		if !strings.HasPrefix(key, "edit.") {
			continue
		}
		p := strings.TrimPrefix(key, "edit.")
		val := vs[len(vs)-one]
		var value any = val
		leaf := p[strings.LastIndex(p, ".")+one:]
		switch leaf {
		case "required", "allow_unknown":
			value = val == "true"
		case "min", "max":
			if val == "" {
				value = nil
			} else {
				n, err := strconv.ParseFloat(val, float64Bits)
				if err != nil {
					return nil, "", unprocessable("Enter a number for the minimum or maximum.", nil)
				}
				value = n
			}
		case "audiences":
			value = splitKeys(val)
		case "value":
			if strings.Contains(p, ".when.") || strings.HasPrefix(p, "disqualifiers.") {
				value = parseScalar(val)
			}
		}
		setEditor(root, strings.Split(p, "."), value)
	}
	for key, vs := range r.PostForm {
		if !strings.HasPrefix(key, "options.") {
			continue
		}
		opts := []any{}
		for _, line := range strings.Split(vs[len(vs)-one], "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			v, l, ok := strings.Cut(line, "|")
			if !ok {
				l = v
			}
			opts = append(opts, map[string]any{"value": strings.TrimSpace(v), "label": strings.TrimSpace(l)})
		}
		setEditor(root, strings.Split(strings.TrimPrefix(key, "options.")+".options", "."), opts)
	}
	triage := map[string][]string{}
	for key, vs := range r.PostForm {
		if strings.HasPrefix(key, "triage.") && strings.HasSuffix(key, ".option") {
			opt := strings.TrimSpace(vs[len(vs)-one])
			if opt != "" {
				triage[opt] = splitKeys(r.FormValue(strings.TrimSuffix(key, ".option") + ".tracks"))
			}
		}
	}
	root["triage_maps"] = triage
	action := r.FormValue("editor_action")
	if action == "" {
		action = "save"
	}
	if kind, p, ok := strings.Cut(action, ":"); ok {
		parts := strings.Split(p, ".")
		if kind == "add" {
			var item any
			switch parts[len(parts)-one] {
			case "tracks":
				item = map[string]any{"id": newID(), "title": "New track", "screens": []any{}}
			case "screens":
				item = map[string]any{"id": newID(), "title": "New screen", "fields": []any{}}
			case "fields":
				item = map[string]any{"id": newID(), "label": "New question", "type": "text"}
			case "disqualifiers":
				item = map[string]any{"field_id": "", "op": "eq", "value": "", "message": ""}
			case "all", "any":
				item = map[string]any{"field": "", "op": "eq", "value": ""}
			default:
				return nil, "", unprocessable("Choose an editor action from the form.", nil)
			}
			arr, _ := getEditor(root, parts).([]any)
			setEditor(root, parts, append(arr, item))
		} else if kind == "remove" {
			idx, err := strconv.Atoi(parts[len(parts)-one])
			if err != nil {
				return nil, "", unprocessable("Choose an item from the form.", nil)
			}
			parent := parts[:len(parts)-one]
			arr, _ := getEditor(root, parent).([]any)
			if idx >= zero && idx < len(arr) {
				setEditor(root, parent, append(arr[:idx], arr[idx+one:]...))
			}
		}
	}
	cleanConditions(root)
	raw, err := json.Marshal(root)
	return raw, action, err
}
func splitKeys(s string) []string {
	xs := []string{}
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			xs = append(xs, x)
		}
	}
	return xs
}
func parseScalar(s string) any {
	var v any
	if json.Unmarshal([]byte(s), &v) == nil {
		return v
	}
	return s
}
func getEditor(node any, path []string) any {
	if len(path) == zero {
		return node
	}
	switch n := node.(type) {
	case map[string]any:
		return getEditor(n[path[zero]], path[one:])
	case []any:
		i, e := strconv.Atoi(path[zero])
		if e == nil && i >= zero && i < len(n) {
			return getEditor(n[i], path[one:])
		}
	}
	return nil
}
func setEditor(node any, path []string, value any) {
	if len(path) == zero {
		return
	}
	switch n := node.(type) {
	case map[string]any:
		if len(path) == one {
			n[path[zero]] = value
			return
		}
		if n[path[zero]] == nil {
			n[path[zero]] = map[string]any{}
		}
		setEditor(n[path[zero]], path[one:], value)
	case []any:
		i, e := strconv.Atoi(path[zero])
		if e == nil && i >= zero && i < len(n) {
			if len(path) == one {
				n[i] = value
			} else {
				setEditor(n[i], path[one:], value)
			}
		}
	}
}
func cleanConditions(node any) {
	switch n := node.(type) {
	case map[string]any:
		for k, v := range n {
			cleanConditions(v)
			if k == "when" {
				c, _ := v.(map[string]any)
				if c["field"] == "" && lenArray(c["all"]) == zero && lenArray(c["any"]) == zero {
					delete(n, k)
				}
			}
		}
	case []any:
		for _, v := range n {
			cleanConditions(v)
		}
	}
}
func lenArray(v any) int { xs, _ := v.([]any); return len(xs) }

func (s *Server) readFormEdit(w http.ResponseWriter, r *http.Request, v viewer) ([]byte, bool) {
	if strings.Contains(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		raw, action, err := decodeEditor(r)
		if err != nil {
			s.fail(w, r, err)
			return nil, false
		}
		if action != "save" {
			var draft editorDraft
			if err := json.Unmarshal(raw, &draft); err != nil {
				s.fail(w, r, err)
				return nil, false
			}
			n := zero
			if r.PathValue("id") != "" {
				_, ver, err := s.formHead(r.Context(), r.PathValue("id"))
				if err != nil {
					s.fail(w, r, err)
					return nil, false
				}
				n = ver.Number
			}
			s.renderEditor(w, r, v, r.PathValue("id"), n, draft.Definition, draft.Triage, draft.Rules, "Changes have not been saved.", http.StatusOK)
			return nil, false
		}
		return raw, true
	}
	raw, err := readBody(r, int64(mbBytes))
	if err != nil {
		s.fail(w, r, err)
		return nil, false
	}
	return raw, true
}
