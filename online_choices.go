package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

// One kind of help can mean several questionnaires: a business client may be starting an
// LLC or a nonprofit. Before the questions start, clients say what they need, and get the
// questions for all of it.

type onlineChoice struct {
	ID       string `json:"id"`
	AreaID   string `json:"practice_area_id"`
	Label    string `json:"label"`
	About    string `json:"about"`
	FormID   string `json:"form_id"`
	FormName string `json:"form_name"`
}

type choiceGroup struct {
	Name    string
	Choices []onlineChoice
}

// onlineChoices lists every choice whose form is still in use, by practice area and place.
func (s *Server) onlineChoices(ctx context.Context) (map[string][]onlineChoice, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT c.id,c.practice_area_id,c.label,c.about,f.id,f.title FROM online_choices c JOIN forms f ON f.id=c.form_id
		WHERE NOT EXISTS (SELECT 1 FROM form_archives a WHERE a.form_id=f.id) ORDER BY c.practice_area_id,c.place`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]onlineChoice{}
	for rows.Next() {
		var c onlineChoice
		if err := rows.Scan(&c.ID, &c.AreaID, &c.Label, &c.About, &c.FormID, &c.FormName); err != nil {
			return nil, err
		}
		out[c.AreaID] = append(out[c.AreaID], c)
	}
	return out, rows.Err()
}

// visitorChoices is what someone who asked for help with this practice area picks from. An
// area with its own choices offers those. One with a form of its own offers nothing, since
// there is nothing to decide. Any other area offers everything the firm has questions for,
// under the help it belongs to, and the general questionnaire for none of these.
func (s *Server) visitorChoices(ctx context.Context, area string) ([]choiceGroup, error) {
	choices, err := s.onlineChoices(ctx)
	if err != nil || len(choices) == zero {
		return nil, err
	}
	if own := choices[area]; len(own) > zero {
		return []choiceGroup{{Choices: own}}, nil
	}
	online, err := s.onlineForms(ctx)
	if err != nil {
		return nil, err
	}
	direct := map[string]onlineForm{}
	for _, f := range online {
		direct[f.AreaID] = f
	}
	if direct[area].FormID != "" || direct[""].FormID != "" {
		return nil, nil
	}
	areas, err := s.offeredAreas(ctx)
	if err != nil {
		return nil, err
	}
	var out []choiceGroup
	for _, a := range areas {
		group := choiceGroup{Name: a.Shown(), Choices: choices[a.ID]}
		if f := direct[a.ID]; len(group.Choices) == zero && f.FormID != "" {
			group.Choices = []onlineChoice{{ID: "area-" + a.ID, Label: a.Shown(), About: a.Says(), FormID: f.FormID}}
			group.Name = ""
		}
		if len(group.Choices) > zero {
			out = append(out, group)
		}
	}
	general, err := s.boolSetting(ctx, "offer_general_questions")
	if err != nil {
		return nil, err
	}
	if general || len(out) == zero {
		out = append(out, choiceGroup{Choices: []onlineChoice{{ID: "general", Label: "None of these", About: "We'll ask a few general questions, and talk it through when we meet", FormID: SeedForm().ID}}})
	}
	return out, nil
}

// sendChoices is what the client still has to pick before the questions that came with an
// online booking, if anything. Once one is answered, the questionnaire they are in stays.
func (s *Server) sendChoices(ctx context.Context, lead leadRow, p leadPayload) ([]choiceGroup, error) {
	if p.FormID != "" || lead.ID == "" {
		return nil, nil
	}
	var started bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM answers WHERE send_id=$1) OR EXISTS(SELECT 1 FROM form_sends WHERE id=$1 AND state<>'sent')`, lead.ID).Scan(&started); err != nil || started {
		return nil, err
	}
	return s.visitorChoices(ctx, areaOf(lead))
}

// pickedForm is the one questionnaire for everything they picked.
func (s *Server) pickedForm(ctx context.Context, groups []choiceGroup, m map[string]any) (string, error) {
	var ids []string
	for _, g := range groups {
		for _, c := range g.Choices {
			if slices.Contains(postedList(m, "choice"), any(c.ID)) && !slices.Contains(ids, c.FormID) {
				ids = append(ids, c.FormID)
			}
		}
	}
	if len(ids) == zero {
		return "", unprocessable("Please choose at least one. If you're not sure, pick the closest and we'll sort it out together.", nil)
	}
	// The general questionnaire is for someone who found nothing else.
	if general := slices.Index(ids, SeedForm().ID); general >= zero && len(ids) > one {
		ids = slices.Delete(ids, general, general+one)
	}
	if err := s.ensureSeed(ctx); err != nil {
		return "", err
	}
	return s.combinedForm(ctx, ids)
}

// publicChooseForm keeps what the visitor picked and takes them to those questions.
func (s *Server) publicChooseForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.publicPostToken(w, r); !ok {
		return
	}
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	lead, p, err := s.choosingLead(r, str(m, "lead_id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	groups, err := s.sendChoices(r.Context(), lead, p)
	form := p.FormID
	if err == nil && len(groups) > zero {
		if form, err = s.pickedForm(r.Context(), groups, m); err == nil {
			p.FormID = form
			if previewNonce(r.Context()) != "" {
				err = s.savePreview(r.Context(), lead.ID, lead.Step, areaOf(lead), p)
			} else if err = s.ensurePublicQuestionnaire(r.Context(), lead, p); err == nil {
				err = s.keepChoice(r.Context(), lead.ID, form)
			}
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		s.publicRedirect(w, r, "questionnaire", lead.ID, stepString(r))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead.ID, "form_id": form})
}

func (s *Server) choosingLead(r *http.Request, id string) (lead leadRow, p leadPayload, err error) {
	if previewNonce(r.Context()) != "" {
		lead, p, err = s.previewState(r.Context())
	} else if lead, err = s.leadForStep(r, id); err == nil {
		if err = s.bindToken(r, lead); err == nil {
			err = json.Unmarshal([]byte(lead.Payload), &p)
		}
		if err == nil {
			err = s.matterVisible(r.Context(), "", p.MatterID)
		}
	}
	if err == nil && lead.Step != "paid" && lead.Step != "booked" {
		err = unprocessable("Confirm your appointment first.", nil)
	}
	return lead, p, err
}

// keepChoice moves the questionnaire to the one picked. The send and the pick change
// together, and only while no question is answered.
func (s *Server) keepChoice(ctx context.Context, lead, form string) error {
	_, version, err := s.formHead(ctx, form)
	if err != nil {
		return err
	}
	_, err = s.c.DB.ExecContext(ctx, `WITH moved AS (UPDATE form_sends SET form_version_id=$2,updated_at=$4 WHERE id=$1 AND state='sent' AND NOT EXISTS(SELECT 1 FROM answers WHERE send_id=$1) RETURNING id)
		UPDATE leads SET payload_json=jsonb_set(payload_json::jsonb,'{form_id}',to_jsonb($3::text))::text,updated_at=$4 WHERE id IN (SELECT id FROM moved)`, lead, version.ID, form, s.now())
	return err
}

// portalChoices is the same pick for a client who left the website before making it and
// opens the questionnaire in the portal.
func (s *Server) portalChoices(ctx context.Context, send string) ([]choiceGroup, error) {
	lead, p, err := s.bookedOnline(ctx, send)
	if err != nil || lead.ID == "" {
		return nil, err
	}
	return s.sendChoices(ctx, lead, p)
}

// bookedOnline is what a client told the firm when they booked online, for the
// questionnaire that came with it. Any other questionnaire answers an empty lead.
func (s *Server) bookedOnline(ctx context.Context, send string) (leadRow, leadPayload, error) {
	var p leadPayload
	lead, err := s.loadLead(ctx, send)
	if isInputCode(err, "not_found") || err == nil && lead.Source != "public" {
		return leadRow{}, p, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(lead.Payload), &p)
	}
	return lead, p, err
}

func (s *Server) chooseSendFormAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	id := r.PathValue("id")
	if err := s.sendAccess(r.Context(), v, id); err != nil {
		s.fail(w, r, err)
		return
	}
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	groups, err := s.portalChoices(r.Context(), id)
	form := ""
	if err == nil && len(groups) > zero {
		if form, err = s.pickedForm(r.Context(), groups, m); err == nil {
			err = s.keepChoice(r.Context(), id, form)
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"id": id, "form_id": form})
}

func (s *Server) onlineChoicesAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	choices, err := s.onlineChoices(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := []onlineChoice{}
	for _, list := range choices {
		out = append(out, list...)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

type choiceArea struct {
	AreaID, AreaName string
	Choices, Rows    []onlineChoice
}

// choiceSetup lists each practice area's choices for the settings page, with empty lines
// to add more.
func (s *Server) choiceSetup(ctx context.Context) ([]choiceArea, error) {
	areas, err := s.activePracticeAreas(ctx)
	if err != nil {
		return nil, err
	}
	choices, err := s.onlineChoices(ctx)
	if err != nil {
		return nil, err
	}
	var out []choiceArea
	for _, a := range areas {
		had := choices[a.ID]
		rows := append(append([]onlineChoice{}, had...), onlineChoice{}, onlineChoice{}, onlineChoice{})
		out = append(out, choiceArea{AreaID: a.ID, AreaName: a.Name, Choices: had, Rows: rows})
	}
	return out, nil
}

// saveOnlineChoicesAPI replaces the choices of one practice area, in the order sent. One
// with no label is left out, so clearing a row removes it.
func (s *Server) saveOnlineChoicesAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	area := str(m, "practice_area_id")
	if err := s.validatePublicPracticeArea(r.Context(), area); err != nil {
		s.fail(w, r, err)
		return
	}
	tx, err := s.c.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM online_choices WHERE practice_area_id=$1`, area); err != nil {
		s.fail(w, r, err)
		return
	}
	saved := zero
	for _, c := range postedChoices(m) {
		if c.Label == "" {
			continue
		}
		var active bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM forms f WHERE f.id=$1 AND NOT EXISTS (SELECT 1 FROM form_archives a WHERE a.form_id=f.id))`, c.FormID).Scan(&active); err != nil {
			s.fail(w, r, err)
			return
		}
		if !active {
			s.fail(w, r, unprocessable("Choose a form from the list for "+c.Label+". An archived form can't be used online.", nil))
			return
		}
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO online_choices(id,practice_area_id,label,about,form_id,place,updated_by,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
			newID(), area, c.Label, c.About, c.FormID, saved, v.UserID, s.now()); err != nil {
			s.fail(w, r, err)
			return
		}
		saved++
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"practice_area_id": area, "saved": saved})
}

// postedChoices reads the list a program sends, or the rows of the page's form.
func postedChoices(m map[string]any) []onlineChoice {
	var out []onlineChoice
	if list, ok := m["choices"].([]any); ok {
		for _, item := range list {
			if c, ok := item.(map[string]any); ok {
				out = append(out, onlineChoice{Label: strings.TrimSpace(str(c, "label")), About: strings.TrimSpace(str(c, "about")), FormID: str(c, "form_id")})
			}
		}
		return out
	}
	labels, abouts, ids := postedList(m, "choice_label"), postedList(m, "choice_about"), postedList(m, "choice_form")
	for i := range labels {
		if i >= len(abouts) || i >= len(ids) {
			break
		}
		row := map[string]any{"label": labels[i], "about": abouts[i], "form_id": ids[i]}
		out = append(out, onlineChoice{Label: strings.TrimSpace(str(row, "label")), About: strings.TrimSpace(str(row, "about")), FormID: str(row, "form_id")})
	}
	return out
}

// postedList is every value sent under one name.
func postedList(m map[string]any, name string) []any {
	if list, ok := m[name].([]any); ok {
		return list
	}
	return []any{m[name]}
}
