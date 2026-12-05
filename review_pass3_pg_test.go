package intake

import (
	"context"
	"testing"
	"time"
)

func TestReviewPass3LegacyOutageDedupe(t *testing.T) {
	for _, kind := range []string{"legacy", "outage:", "continuation:"} {
		t.Run(kind, func(t *testing.T) {
			s, now, titles, lead := pass2AlertServer(t)
			// Keep this test about outages, with no active continuation notice.
			if _, err := s.c.DB.Exec(`UPDATE leads SET paid=true,step_reached='paid' WHERE id=$1`, lead); err != nil {
				t.Fatal(err)
			}
			id := newID()
			if kind != "legacy" {
				id = kind + id
			}
			if _, err := s.c.DB.Exec(`INSERT INTO outage_alerts(id,claimed_at) VALUES ($1,$2)`, id, *now); err != nil {
				t.Fatal(err)
			}
			for _, at := range []time.Time{now.Add(-durationMinutes((hoursPerDay + one) * sixty)), *now} {
				if _, err := s.c.DB.Exec(`INSERT INTO card_attempts(id,lead_id,attempted_at) VALUES ($1,$2,$3)`, newID(), lead, at); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			if err := s.watchOutage(ctx); err != nil {
				t.Fatal(err)
			}
			want := zero
			if kind == "continuation:" {
				want = one
			}
			if len(*titles) != want {
				t.Fatalf("%s dedupe: %v", kind, *titles)
			}
			*now = now.Add(durationMinutes((ten + three) * sixty))
			// A fresh attempt and expired alert window allow a new outage notice.
			if _, err := s.c.DB.Exec(`INSERT INTO card_attempts(id,lead_id,attempted_at) VALUES ($1,$2,$3)`, newID(), lead, *now); err != nil {
				t.Fatal(err)
			}
			if err := s.watchOutage(ctx); err != nil {
				t.Fatal(err)
			}
			if len(*titles) != want+one {
				t.Fatal("expired alert claim suppressed outage")
			}
		})
	}
}
