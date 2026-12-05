package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func saveTriage(ctx context.Context, tx *sql.Tx, version string, raw []byte) error {
	var body struct {
		Triage map[string][]string `json:"triage_maps"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	if body.Triage == nil {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM triage_maps WHERE form_version_id=$1`, version); err != nil {
		return err
	}
	for option, tracks := range body.Triage {
		b, err := json.Marshal(tracks)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO triage_maps (id,form_version_id,option_value,track_ids_json) VALUES ($1,$2,$3,$4)`, newID(), version, option, string(b)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) triageForm(ctx context.Context, version, option string, def forms.Form) (forms.Form, error) {
	if option == "" {
		return def, nil
	}
	var raw string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT track_ids_json FROM triage_maps WHERE form_version_id=$1 AND option_value=$2`, version, option).Scan(&raw); err != nil {
		return def, unprocessable("Choose a situation from the triage map.", nil)
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return def, err
	}
	selected := map[string]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	routed := def
	routed.Tracks = nil
	seen := map[string]bool{}
	for _, track := range def.Tracks {
		if !selected[track.ID] {
			continue
		}
		screens := []forms.Screen{}
		for _, screen := range track.Screens {
			if !seen[screen.ID] {
				screens = append(screens, screen)
				seen[screen.ID] = true
			}
		}
		track.Screens = screens
		routed.Tracks = append(routed.Tracks, track)
	}
	if len(routed.Tracks) == zero {
		return def, unprocessable("The triage choice has no tracks.", nil)
	}
	return routed, nil
}
