package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type staffWatchErrors chan string

func (c staffWatchErrors) Write(b []byte) (int, error) { c <- string(b); return len(b), nil }
func TestStaffPaymentWatchTicker(t *testing.T) {
	s, _ := reviewServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	notices := make(chan string, 4)
	failures := make(staffWatchErrors, 4)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/settings") {
			writeJSON(w, http.StatusOK, []map[string]string{{"key": "payment_record_poll_seconds", "value": "1"}, {"key": "payment_outage_hours", "value": "24"}, {"key": "payment_outage_alert_window_hours", "value": "24"}})
			return
		}
		if r.URL.Path == "/api/v1/notifications" {
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				failures <- fmt.Sprint(err)
			}
			notices <- str(in, "title")
			writeJSON(w, http.StatusCreated, map[string]any{"id": newID()})
			return
		}
		http.NotFound(w, r)
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	s.c.Log = log.New(failures, "", 0)
	now := s.now()
	lead, key, intent := newID(), newID(), newID()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO leads(id,source,step_reached,created_at,updated_at)VALUES($1,'public','payment',$2,$2)`, []any{lead, now}},
		{`INSERT INTO card_attempts(id,lead_id,attempted_at)VALUES($1,$2,$3),($4,$2,$5)`, []any{newID(), lead, now.Add(-durationMinutes(25 * sixty)), newID(), now}},
		{`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,created_at,updated_at)VALUES($1,$2,'synthetic','synthetic',100,$3,$3)`, []any{key, intent, now}},
		{`INSERT INTO card_rejections(intent_id,workflow_key,token_sha256,http_status,code,attempted_at)VALUES($1,$2,'synthetic',403,'scope_denied',$3)`, []any{intent, key, now}},
	} {
		if _, err := s.c.DB.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.StartWatches(ctx); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for len(got) < 2 {
		select {
		case title := <-notices:
			got[title] = true
		case err := <-failures:
			t.Fatal(err)
		}
	}
	if !got["Card could not be processed; review intake"] {
		t.Fatalf("ticker did not retry rejection notices: %v", got)
	}
	cancel()
}
