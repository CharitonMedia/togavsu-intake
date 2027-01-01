package intake

import (
	"context"
	"errors"
	"sync"
	"time"
)

// RunWatches runs each watch once: the payment watch, including retrying card
// rejection notices, and the abandoned public booking watch. One failing does not
// stop the other.
func (s *Server) RunWatches(ctx context.Context) error {
	return errors.Join(s.watchOutage(ctx), s.watchAbandoned(ctx))
}

// pollSettings keeps the settings one poller, or one request, read for a minute. The core writes an audit
// row each time a module reads its settings, so a one-second poll that read them every
// time added a row a second for nothing.
type pollSettings struct {
	mu, keyMu sync.Mutex
	stepKey   []byte
	keyAt     time.Time
	at        time.Time
	values    map[string]string
	zone      kept[string]
	hosted    kept[hostedConfig]
}

// kept is one answer from the core, reused for a minute.
type kept[T any] struct {
	mu    sync.Mutex
	at    time.Time
	value T
}

func (k *kept[T]) get(now time.Time, read func() (T, error)) (T, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.at.IsZero() && now.Sub(k.at) < durationMinutes(one) {
		return k.value, nil
	}
	value, err := read()
	if err == nil {
		k.at, k.value = now, value
	}
	return value, err
}

type pollSettingsKey struct{}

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
	ctx = context.WithValue(ctx, pollSettingsKey{}, &pollSettings{})
	go func() {
		defer ticker.Stop()
		failing := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// The core may be down for a while. Say so once, and once it is back.
				err := s.RunWatches(ctx)
				if err != nil && !failing {
					s.c.Log.Printf("intake: payment watch failed; each poll retries: %v", err)
				}
				if err == nil && failing {
					s.c.Log.Print("intake: payment watch is running again")
				}
				failing = err != nil
			}
		}
	}()
	return nil
}
