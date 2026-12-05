package intake

import (
	"context"
	"database/sql"
	"time"
)

// Counts inherit the same walls as record lists; a widget must not reveal the
// existence of an otherwise hidden intake through its totals.
func (s *Server) visibleIntakeCounts(ctx context.Context, v viewer, since time.Time) (int, int, error) {
	counts := []int{zero, zero}
	for i, query := range []string{
		`SELECT matter_id FROM leads WHERE created_at >= $1`,
		`SELECT matter_id FROM intake_calls WHERE created_at >= $1`,
	} {
		rows, err := s.c.DB.QueryContext(ctx, query, since)
		if err != nil {
			return zero, zero, err
		}
		for rows.Next() {
			var matter sql.NullString
			if err := rows.Scan(&matter); err != nil {
				rows.Close()
				return zero, zero, err
			}
			if matter.Valid && s.matterVisible(ctx, v.Token, matter.String) != nil {
				continue
			}
			counts[i]++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return zero, zero, err
		}
		rows.Close()
	}
	return counts[zero], counts[one], nil
}
