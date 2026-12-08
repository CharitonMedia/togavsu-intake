package intake

import (
	"bytes"
	"html"
	"html/template"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func (s *Server) matterQuestionnairesPage(w http.ResponseWriter, r *http.Request, v viewer) {
	matterID := r.URL.Query().Get("matter_id")
	if err := s.matterVisible(r.Context(), v.Token, matterID); err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.listSends(r.Context(), matterID, v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, http.StatusOK, "matter_q", map[string]any{
		"Title": "Questionnaires", "Context": contextToken(r), "MatterID": matterID,
		"Portal": s.portalNote(r.Context(), v.Token), "Sends": rows,
	})
}

func (s *Server) sendPage(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.matterVisible(r.Context(), v.Token, r.URL.Query().Get("matter_id")); err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, http.StatusOK, "send", map[string]any{
		"Title": "Send questionnaire", "Context": contextToken(r), "MatterID": r.URL.Query().Get("matter_id"),
		"Portal": s.portalNote(r.Context(), v.Token),
	})
}

func (s *Server) formsPage(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.ensureSeed(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	st, err := s.settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, http.StatusOK, "forms", map[string]any{
		"Title": "Intake forms", "Context": contextToken(r), "Settings": st, "Seed": template.HTML(renderDef(SeedForm(), forms.AudienceStaff)),
	})
}

func (s *Server) formPage(w http.ResponseWriter, r *http.Request, v viewer) {
	head, ver, err := s.formHead(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	def, _ := parseDefinition(ver.Definition)
	s.render(w, http.StatusOK, "form", map[string]any{
		"Title": head.Title, "Context": contextToken(r), "ID": head.ID, "Version": ver.Number,
		"Body": template.HTML(renderDef(def, forms.AudienceStaff)),
	})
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
	aud := forms.Audience(r.URL.Query().Get("audience"))
	if aud == "" {
		aud = forms.AudienceStaff
	}
	s.render(w, http.StatusOK, "preview", map[string]any{
		"Title": "Preview", "Audience": aud, "Body": template.HTML(renderDef(def, aud)),
	})
}

func (s *Server) clientQuestionnairePage(w http.ResponseWriter, r *http.Request, v viewer) {
	matterID := r.URL.Query().Get("matter_id")
	if matterID == "" {
		matterID = v.MatterID
	}
	if err := s.matterVisible(r.Context(), v.Token, matterID); err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.listSends(r.Context(), matterID, v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var buf strings.Builder
	for _, row := range rows {
		if row["state"] == "closed" {
			buf.WriteString("<p>This questionnaire is closed.</p>")
			continue
		}
		id, _ := row["id"].(string)
		def, _, err := s.sendForm(r.Context(), id)
		if err != nil {
			continue
		}
		ans, err := s.loadAnswers(r.Context(), id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		opts := forms.RenderOptions{CSRFToken: r.Header.Get(modulekit.FrameSessionCSRFHeader), FormAction: Prefix + "/api/sends/" + id + "/submit", AutosaveURL: Prefix + "/api/sends/" + id + "/autosave"}
		for _, track := range def.Tracks {
			for _, screen := range track.Screens {
				var screenBuf bytes.Buffer
				if err := forms.RenderScreen(&screenBuf, screen, ans, forms.AudienceClient, opts); err != nil {
					s.fail(w, r, err)
					return
				}
				markup := strings.Replace(screenBuf.String(), "</form>", `<input type="hidden" name="context" value="`+html.EscapeString(v.Token)+`"><input type="hidden" name="send_id" value="`+html.EscapeString(id)+`"><button type="submit">Submit questionnaire</button></form>`, one)
				buf.WriteString(markup)
			}
		}
	}
	if buf.Len() == zero {
		buf.WriteString("<p>No open questionnaire has been sent.</p>")
	}
	s.render(w, http.StatusOK, "client_q", map[string]any{
		"Title": "Intake questionnaire", "Context": contextToken(r), "MatterID": matterID,
		"Body": template.HTML(buf.String()), "Offline": template.JS(forms.OfflineQueueJS), "Repeat": template.JS(forms.RepeatingJS),
	})
}

func renderDef(def forms.Form, aud forms.Audience) string {
	var buf bytes.Buffer
	for _, track := range def.Tracks {
		for _, screen := range track.Screens {
			_ = forms.RenderScreen(&buf, screen, nil, aud, forms.RenderOptions{})
		}
	}
	return buf.String()
}
