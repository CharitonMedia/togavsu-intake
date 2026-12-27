package intake

import (
	"context"
	"time"
)

// A details request is the firm's ask for more information on a matter. It is kept in
// the module so the client's portal can show it, one row per client party on the matter.
type detailsRequest struct {
	ID      string
	Message string
	At      time.Time
}

// recordDetailsRequests saves the request once per client party. key is the request's
// idempotency key: a retry with the same key on the same matter and contact saves once.
func (s *Server) recordDetailsRequests(ctx context.Context, matter, key, message, by string, contacts []string) error {
	now := s.now()
	for _, contact := range contacts {
		if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO details_requests(id,matter_id,contact_id,request_key,message,requested_by,created_at) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (request_key,matter_id,contact_id) DO NOTHING`,
			newID(), matter, contact, key, message, by, now); err != nil {
			return err
		}
	}
	return nil
}

// openDetails lists the unanswered details requests of one matter. An empty contact
// lists each distinct outstanding request on the matter once; a contact limits the
// list to that client.
func (s *Server) openDetails(ctx context.Context, matter, contact string) ([]detailsRequest, error) {
	var (
		q    string
		args []any
	)
	if contact != "" {
		q = `SELECT id,message,created_at FROM details_requests WHERE matter_id=$1 AND contact_id=$2 AND answered_at IS NULL ORDER BY created_at`
		args = []any{matter, contact}
	} else {
		q = `SELECT id,message,created_at FROM (SELECT DISTINCT ON (request_key) id,message,created_at FROM details_requests WHERE matter_id=$1 AND answered_at IS NULL ORDER BY request_key,created_at) t ORDER BY created_at`
		args = []any{matter}
	}
	rows, err := s.c.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []detailsRequest{}
	for rows.Next() {
		var r detailsRequest
		if err := rows.Scan(&r.ID, &r.Message, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// detailsView renders the rows for a JSON response or a page. The date is in the firm's
// zone, as elsewhere on the staff screens.
func detailsView(rows []detailsRequest, loc *time.Location) []map[string]any {
	out := []map[string]any{}
	for _, r := range rows {
		out = append(out, map[string]any{"id": r.ID, "message": r.Message, "requested_at": r.At.In(loc).Format("2006-01-02 15:04 MST")})
	}
	return out
}

// answerDetails marks the matter's unanswered requests for the send's client as
// answered. The client's resubmission is the revision returning to the reviewer.
func (s *Server) answerDetails(ctx context.Context, sendID string) error {
	_, err := s.c.DB.ExecContext(ctx, `UPDATE details_requests SET answered_at=$2
		WHERE matter_id=(SELECT matter_id FROM form_sends WHERE id=$1)
		  AND contact_id=(SELECT contact_id FROM form_sends WHERE id=$1)
		  AND answered_at IS NULL`, sendID, s.now())
	return err
}
