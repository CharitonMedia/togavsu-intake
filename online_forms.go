package intake

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
)

// onlineFormID is the form an online visitor answers for a practice area when they pick
// none: the area's own, or the first they could pick, or the firm's pick for all other
// areas, or the general questionnaire Intake comes with. An archived form is passed over.
func (s *Server) onlineFormID(ctx context.Context, area string) (string, error) {
	var id string
	err := s.c.DB.QueryRowContext(ctx, `SELECT o.form_id FROM (
			SELECT form_id,practice_area_id,-1 AS place FROM online_forms UNION ALL SELECT form_id,practice_area_id,place FROM online_choices WHERE practice_area_id<>'') o
		WHERE o.practice_area_id IN ($1,'') AND NOT EXISTS (SELECT 1 FROM form_archives a WHERE a.form_id=o.form_id)
		ORDER BY o.practice_area_id DESC,o.place LIMIT 1`, area).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return SeedForm().ID, nil
	}
	return id, err
}

type onlineForm struct {
	AreaID   string `json:"practice_area_id"`
	AreaName string `json:"practice_area"`
	FormID   string `json:"form_id"`
	FormName string `json:"form_name"`
}

// onlineForms lists every active practice area with its form, then all other areas.
func (s *Server) onlineForms(ctx context.Context) ([]onlineForm, error) {
	areas, err := s.activePracticeAreas(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT o.practice_area_id,f.id,f.title FROM online_forms o JOIN forms f ON f.id=o.form_id
		WHERE NOT EXISTS (SELECT 1 FROM form_archives a WHERE a.form_id=f.id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	picked := map[string]onlineForm{}
	for rows.Next() {
		var f onlineForm
		if err := rows.Scan(&f.AreaID, &f.FormID, &f.FormName); err != nil {
			return nil, err
		}
		picked[f.AreaID] = f
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]onlineForm, zero, len(areas)+one)
	for _, area := range append(areas, practiceArea{Name: "Any other area"}) {
		f := picked[area.ID]
		f.AreaID, f.AreaName = area.ID, area.Name
		out = append(out, f)
	}
	return out, nil
}

func (s *Server) onlineFormsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	rows, err := s.onlineForms(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

// saveOnlineFormAPI picks the form for one practice area, or takes the pick away when
// form_id is empty.
func (s *Server) saveOnlineFormAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	area, form := str(m, "practice_area_id"), str(m, "form_id")
	if area != "" {
		if err := s.validatePublicPracticeArea(r.Context(), area); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if form == "" {
		if _, err := s.c.DB.ExecContext(r.Context(), `DELETE FROM online_forms WHERE practice_area_id=$1`, area); err != nil {
			s.fail(w, r, err)
			return
		}
		s.done(w, r, http.StatusOK, map[string]any{"practice_area_id": area, "form_id": ""})
		return
	}
	var active bool
	if err := s.c.DB.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM forms f WHERE f.id=$1 AND NOT EXISTS (SELECT 1 FROM form_archives a WHERE a.form_id=f.id))`, form).Scan(&active); err != nil {
		s.fail(w, r, err)
		return
	}
	if !active {
		s.fail(w, r, unprocessable("Choose a form from the list. An archived form can't be used online.", nil))
		return
	}
	if _, err := s.c.DB.ExecContext(r.Context(), `INSERT INTO online_forms(practice_area_id,form_id,updated_by,updated_at) VALUES($1,$2,$3,$4)
		ON CONFLICT(practice_area_id) DO UPDATE SET form_id=EXCLUDED.form_id,updated_by=EXCLUDED.updated_by,updated_at=EXCLUDED.updated_at`, area, form, v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"practice_area_id": area, "form_id": form})
}
