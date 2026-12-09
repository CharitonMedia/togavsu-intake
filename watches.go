package intake

import (
	"context"
	"time"
)

// StartWatches starts the payment watch, including retrying card rejection
// notices. The existing payment poll setting controls its ticker.
func (s *Server) StartWatches(ctx context.Context) error {
	interval, err := s.intSetting(ctx, "payment_record_poll_seconds")
	if err != nil {
		return err
	}
	if interval < one {
		return unprocessable("Set a positive payment recording poll interval in Intake settings.", nil)
	}
	ticker := time.NewTicker(durationSeconds(interval))
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.watchOutage(ctx); err != nil {
					s.c.Log.Print("intake: payment watch failed; next poll will retry")
				}
			}
		}
	}()
	return nil
}
