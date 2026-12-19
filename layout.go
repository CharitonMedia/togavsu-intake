package intake

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Screen layouts (core PRD 8.6). Every staff screen Intake serves in a frame is a list of
// panels the manifest declares under layout_pages. Each person moves, hides and saves
// setups of those panels with the setup bar and Customize buttons; the core keeps the
// arrangement, and the screen draws its panels in that order. When the core can't be
// reached the screen draws the panels in the declared order with no bar.

// layoutAction is the frame address the layout forms post to; Handler mounts
// modulekit.LayoutFormHandler at /layout/.
const layoutAction = Prefix + "/layout"

// Layout page ids as the manifest declares them under layout_pages.
const (
	layoutHome           = "home"
	layoutLead           = "lead"
	layoutPhone          = "phone"
	layoutCall           = "call"
	layoutQuestionnaires = "questionnaires"
	layoutForms          = "forms"
	layoutForm           = "form"
	layoutAnswers        = "answers"
	layoutSettings       = "settings"
)

var (
	layoutOnce  sync.Once
	layoutPages map[string]modulekit.LayoutPage
	layoutErr   error
)

// declaredLayouts reads layout_pages from the embedded manifest once.
func declaredLayouts() (map[string]modulekit.LayoutPage, error) {
	layoutOnce.Do(func() {
		raw, err := fs.ReadFile(packageFS, "package/togavsu-module.yaml")
		if err != nil {
			layoutErr = err
			return
		}
		m, err := modulekit.ParseManifest(raw)
		if err != nil {
			layoutErr = err
			return
		}
		layoutPages = map[string]modulekit.LayoutPage{}
		for _, p := range m.LayoutPages {
			layoutPages[p.ID] = p
		}
	})
	return layoutPages, layoutErr
}

func (s *Server) layoutClient() modulekit.LayoutClient {
	return modulekit.LayoutClient{Core: s.c.Core, Token: s.c.Token, Module: ID, HTTP: s.c.HTTP}
}

// layoutPanel is one drawn panel: its title, Customize buttons and body.
type layoutPanel struct {
	ID, Title     string
	Buttons, Body template.HTML
}

// screenLayout is what a screen template draws: the setup bar, the two columns, the
// Customize list of hidden panels, and on a form screen the hidden panels it still
// carries (Held) so the form keeps every field.
type screenLayout struct {
	Page       string
	Editing    bool
	Bar        template.HTML
	HiddenList template.HTML
	Main, Side []layoutPanel
	Held       []layoutPanel
}

// layoutView reads the viewer's arrangement of page. back is the screen's path under
// Prefix that the layout forms return to. live is false when the core couldn't answer;
// the view then holds the declared order and draws no controls.
func (s *Server) layoutView(r *http.Request, v viewer, page, back string) (modulekit.LayoutView, bool, error) {
	q := url.Values{}
	for k, vals := range r.URL.Query() {
		q[k] = append([]string(nil), vals...)
	}
	editing := q.Get(modulekit.EditParam) == "1"
	notice := q.Get(modulekit.NoticeParam)
	q.Del(modulekit.EditParam)
	q.Del(modulekit.NoticeParam)
	q.Del("message")
	if v.Token != "" {
		q.Set(modulekit.ContextParam, v.Token)
	}
	view := modulekit.LayoutView{Page: page, Action: layoutAction, Back: Prefix + back, Context: v.Token,
		CSRF: firstNonEmpty(r.Header.Get(modulekit.FrameSessionCSRFHeader), r.FormValue("csrf")), Editing: editing, Notice: notice}
	if enc := q.Encode(); enc != "" {
		view.Back += "?" + enc
	}
	if s.c.Core != "" && s.c.Token != "" && v.Token != "" {
		a, err := s.layoutClient().Arrangement(r.Context(), v.Token, page)
		if err == nil {
			view.Arrangement = a
			return view, true, nil
		}
		s.c.Log.Printf("intake: layout %s: %v", page, err)
	}
	pages, err := declaredLayouts()
	if err != nil {
		return modulekit.LayoutView{}, false, err
	}
	decl, ok := pages[page]
	if !ok {
		return modulekit.LayoutView{}, false, fmt.Errorf("intake: layout page %q is not in the manifest", page)
	}
	view.Editing = false
	for _, p := range decl.Panels {
		view.Arrangement.Panels = append(view.Arrangement.Panels, modulekit.LayoutPanel{ID: p.ID, Title: p.Title, Tab: p.Tab, Side: p.Side, Hidden: p.Hidden})
	}
	return view, false, nil
}

// renderScreen draws a staff screen as panels. Template name draws the page and calls
// "layout" (or its parts) with .Layout; each panel's body is the template
// name.<panel id>, run with data. A panel whose body is empty, such as an admin-only
// panel for staff, is left out. keep carries hidden panels in the page outside
// Customize, for screens that are one form.
func (s *Server) renderScreen(w http.ResponseWriter, r *http.Request, v viewer, status int, name, page, back string, data map[string]any, keep bool) {
	t, err := pageTemplates()
	if err != nil {
		http.Error(w, "page unavailable", http.StatusInternalServerError)
		return
	}
	view, live, err := s.layoutView(r, v, page, back)
	if err != nil {
		s.c.Log.Printf("intake: layout %s: %v", page, err)
		http.Error(w, "page unavailable", http.StatusInternalServerError)
		return
	}
	lay := &screenLayout{Page: page, Editing: live && view.Editing}
	if live {
		lay.Bar = view.Bar()
		lay.HiddenList = view.HiddenPanels("")
	}
	data["Layout"] = lay
	body := func(id string) (template.HTML, bool) {
		var b bytes.Buffer
		if err := t.ExecuteTemplate(&b, name+"."+id, data); err != nil {
			s.c.Log.Printf("intake: render %s.%s: %v", name, id, err)
			return "", false
		}
		if strings.TrimSpace(b.String()) == "" {
			return "", false
		}
		return template.HTML(b.String()), true
	}
	for _, side := range []bool{false, true} {
		for _, p := range view.Column("", side) {
			html, ok := body(p.ID)
			if !ok {
				continue
			}
			lp := layoutPanel{ID: p.ID, Title: p.Title, Body: html}
			if live {
				lp.Buttons = view.Buttons(p.ID)
			}
			if side {
				lay.Side = append(lay.Side, lp)
			} else {
				lay.Main = append(lay.Main, lp)
			}
		}
	}
	if keep && !lay.Editing {
		for _, p := range view.Arrangement.Panels {
			if !p.Hidden || p.Tab != "" {
				continue
			}
			if html, ok := body(p.ID); ok {
				lay.Held = append(lay.Held, layoutPanel{ID: p.ID, Title: p.Title, Body: html})
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		s.c.Log.Printf("intake: render %s: %v", name, err)
	}
}
