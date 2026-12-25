package intake

import (
	"context"
	"errors"
	"time"
)

// RunWatches runs each watch once: the payment watch, including retrying card
// rejection notices, and the abandoned public booking watch. One failing does not
// stop the other.
func (s *Server) RunWatches(ctx context.Context) error {
	return errors.Join(s.watchOutage(ctx), s.watchAbandoned(ctx))
}

// StartWatches runs the watches on a ticker. The existing payment poll setting
// controls it.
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
				if err := s.RunWatches(ctx); err != nil {
					s.c.Log.Print("intake: payment watch failed; next poll will retry")
				}
			}
		}
	}()
	return nil
}
