package intake

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// The core writes an audit row for each read of a module's settings, so the one-second
// poll reads them at most once a minute. Everything else still reads them fresh.
func TestPollReadsSettingsOnceAMinute(t *testing.T) {
	var reads atomic.Int64
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"key":"payment_outage_hours","value":"24"}]`))
	}))
	defer core.Close()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := New(Config{Core: core.URL, Token: "synthetic", HTTP: core.Client(), Now: func() time.Time { return now }})
	poll := context.WithValue(context.Background(), pollSettingsKey{}, &pollSettings{})
	for range 120 {
		if n, err := s.intSetting(poll, "payment_outage_hours"); err != nil || n != 24 {
			t.Fatal(n, err)
		}
		now = now.Add(time.Second)
	}
	if reads.Load() != 2 {
		t.Fatalf("two minutes of polling read the settings %d times", reads.Load())
	}
	for range 3 {
		if _, err := s.intSetting(context.Background(), "payment_outage_hours"); err != nil {
			t.Fatal(err)
		}
	}
	if reads.Load() != 5 {
		t.Fatal("a screen was answered from the poll's settings")
	}
}
