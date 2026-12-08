package intake

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
)

type clientIdentity struct {
	ID      string `json:"id"`
	Contact string `json:"linked_contact_id"`
}
type clientIdentityKey struct{}

func (s *Server) currentClient(ctx context.Context, v viewer) (clientIdentity, error) {
	if me, ok := ctx.Value(clientIdentityKey{}).(clientIdentity); ok {
		return me, nil
	}
	var me clientIdentity
	if err := s.call(ctx, http.MethodGet, "/api/v1/me", v.Token, nil, &me); err != nil {
		return me, notFound()
	}
	if me.ID != v.UserID || me.Contact == "" {
		return me, notFound()
	}
	return me, nil
}

func (s *Server) sendAccess(ctx context.Context, v viewer, id string) error {
	var matter, contact string
	err := s.c.DB.QueryRowContext(ctx, `SELECT matter_id, contact_id FROM form_sends WHERE id = $1`, id).Scan(&matter, &contact)
	if err == sql.ErrNoRows {
		return notFound()
	}
	if err != nil {
		return err
	}
	if err := s.matterVisible(ctx, v.Token, matter); err != nil {
		return err
	}
	if v.client() && !v.firm() {
		me, err := s.currentClient(ctx, v)
		if err != nil {
			return err
		}
		if me.ID != v.UserID || me.Contact == "" || me.Contact != contact || (v.MatterID != "" && v.MatterID != matter) {
			return notFound()
		}
	}
	return nil
}

func (s *Server) callAccess(ctx context.Context, v viewer, c storedCall) error {
	if !v.firm() {
		return forbidden()
	}
	if c.MatterID.Valid {
		return s.matterVisible(ctx, v.Token, c.MatterID.String)
	}
	return nil
}

// Run the same record checks for all aliases before reading or changing any data.
func (s *Server) routeAccess(r *http.Request, v viewer) error {
	if strings.HasPrefix(r.URL.Path, "/api/sends/") {
		if err := s.sendAccess(r.Context(), v, r.PathValue("id")); err != nil {
			return err
		}
		if r.Method != http.MethodGet {
			var state string
			if err := s.c.DB.QueryRowContext(r.Context(), `SELECT state FROM form_sends WHERE id = $1`, r.PathValue("id")).Scan(&state); err != nil {
				return err
			}
			if state == "closed" {
				return conflictErr("matter_closed", "This questionnaire is closed.", nil)
			}
		}
	}
	return nil
}
