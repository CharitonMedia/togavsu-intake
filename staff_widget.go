package intake

import (
	"net/http"
	"time"
)

func (s *Server) widgetAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	loc := s.location(r.Context(), v.Token)
	now := s.now().In(loc)
	start := weekStart(now)
	leads, calls, err := s.visibleIntakeCounts(r.Context(), v, start.UTC())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"leads": leads, "calls": calls, "total": leads + calls, "since": start.Format("2006-01-02")})
}

func weekStart(now time.Time) time.Time {
	wd := int(now.Weekday())
	if now.Weekday() == time.Sunday {
		wd = seven
	}
	return time.Date(now.Year(), now.Month(), now.Day(), zero, zero, zero, zero, now.Location()).AddDate(zero, zero, -(wd - one))
}
