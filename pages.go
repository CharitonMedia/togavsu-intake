package intake

import (
	"net/http"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func (s *Server) homePage(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.ensureSeed(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	leads, err := s.recentLeads(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	submitted, err := s.recentSubmitted(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	flags, err := s.recentFlags(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, http.StatusOK, "home", map[string]any{
		"Title": "Intake", "Context": contextToken(r), "CSRF": r.Header.Get(modulekit.FrameSessionCSRFHeader), "Message": r.URL.Query().Get("message"),
		"Leads": leads, "Submitted": submitted, "Flags": flags,
	})
}

func (s *Server) phonePage(w http.ResponseWriter, r *http.Request, v viewer) {
	proc, linked := s.cardProcessor(r.Context(), v.Token)
	methods := []string{"check", "cash", "waived", "pro_bono"}
	if linked {
		methods = append([]string{"card"}, methods...)
	}
	note := "Card payments need a payment processor. Check, cash, waived and pro bono are available."
	if linked {
		note = ""
	}
	s.render(w, http.StatusOK, "phone", map[string]any{
		"Title": "New intake call", "Context": contextToken(r), "Methods": methods, "Card": linked, "Processor": proc, "Note": note,
	})
}

func (s *Server) phoneDetailPage(w http.ResponseWriter, r *http.Request, v viewer) {
	row, ok, err := s.callByID(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		s.fail(w, r, notFound())
		return
	}
	if err := s.callAccess(r.Context(), v, row); err != nil {
		s.fail(w, r, err)
		return
	}
	view := s.callView(r.Context(), v, row, false)
	s.render(w, http.StatusOK, "phone_detail", map[string]any{
		"Title": "Intake call", "Context": contextToken(r), "Call": view, "ID": row.ID,
		"Portal": view["message"], "Retry": view["retry"],
	})
}

func (s *Server) widgetPage(w http.ResponseWriter, r *http.Request, v viewer) {
	loc := s.location(r.Context(), v.Token)
	start := weekStart(s.now().In(loc))
	var leads, calls int
	if s.c.DB != nil {
		var err error
		leads, calls, err = s.visibleIntakeCounts(r.Context(), v, start.UTC())
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.render(w, http.StatusOK, "widget", map[string]any{
		"Title": "New intake this week", "Leads": leads, "Calls": calls, "Total": leads + calls,
	})
}
