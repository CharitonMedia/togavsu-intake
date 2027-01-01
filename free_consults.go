package intake

import (
	"context"
	"slices"
	"time"
)

// A firm that reads cases first gives those consultations away, so it can say how many a
// week it has room for. Weeks run Monday to Sunday by the firm's clock.

type isoWeek struct{ year, week int }

func weekOf(at time.Time) isoWeek {
	year, week := at.ISOWeek()
	return isoWeek{year, week}
}

// fullWeeks are the weeks with no free consultation left. It is empty for someone who pays.
func (s *Server) fullWeeks(ctx context.Context, p leadPayload, loc *time.Location) (map[isoWeek]bool, error) {
	if !p.Free {
		return nil, nil
	}
	limit, err := s.intSetting(ctx, "free_consults_per_week")
	if err != nil || limit < one {
		return nil, err
	}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT b.starts_at FROM bookings b JOIN leads l ON l.id=b.lead_id WHERE l.payload_json::jsonb->>'free_consult'='true' AND b.starts_at>$1`, s.now().AddDate(zero, zero, -seven))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	taken, full := map[isoWeek]int{}, map[isoWeek]bool{}
	for rows.Next() {
		var at time.Time
		if err := rows.Scan(&at); err != nil {
			return nil, err
		}
		week := weekOf(at.In(loc))
		taken[week]++
		full[week] = taken[week] >= limit
	}
	return full, rows.Err()
}

// freeSlots leaves out the days of a week with no free consultation left.
func (s *Server) freeSlots(ctx context.Context, p leadPayload, slots []slot) ([]slot, error) {
	full, err := s.fullWeeks(ctx, p, s.location(ctx, ""))
	if err != nil || len(full) == zero {
		return slots, err
	}
	return slices.DeleteFunc(slices.Clone(slots), func(sl slot) bool {
		day, err := time.Parse(time.DateOnly, sl.Date)
		return err != nil || full[weekOf(day)]
	}), nil
}

// freeDay refuses a day in a full week when it is booked.
func (s *Server) freeDay(ctx context.Context, p leadPayload) error {
	if !p.Free {
		return nil
	}
	left, err := s.freeSlots(ctx, p, []slot{{Date: p.Date}})
	if err == nil && len(left) == zero {
		err = conflictErr("slot_unavailable", "That time is no longer available. Choose another time.", nil)
	}
	return err
}
