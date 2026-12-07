package intake

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCivilClockRequiresFirmZone(t *testing.T) {
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/firm-profile", "/api/v1/settings/firm.time_zone":
			http.Error(w, "synthetic firm zone outage", http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected core request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer core.Close()
	s := New(Config{Core: core.URL, HTTP: core.Client()})
	date, clock, err := s.civilClock(context.Background(), "", "2026-12-08T15:00:00Z")
	if !isStatus(err, http.StatusServiceUnavailable) || date != "" || clock != "" {
		t.Fatalf("zone outage must not reinterpret the appointment in UTC: date=%q time=%q err=%v", date, clock, err)
	}
}
