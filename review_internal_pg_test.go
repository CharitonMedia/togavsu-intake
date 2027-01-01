package intake

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
	"github.com/jackc/pgx/v5"
)

func reviewServer(t *testing.T) (*Server, *coretest.Core) {
	t.Helper()
	c := newCore(t)
	var srv *Server
	c.Serve(ID, func(m coretest.Module) http.Handler {
		srv = New(Config{Core: m.CoreURL, Token: m.Token, WebhookSecret: m.WebhookSecret, DB: m.DB})
		return srv.Handler()
	})
	f, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, _, err := modulekit.BuildInstallable(key, f)
	if err != nil {
		t.Fatal(err)
	}
	c.TrustKey("Synthetic intake review", pub)
	c.Install(signed)
	c.ApproveAll(ID)
	return srv, c
}

func TestReviewAtomicRateAndPruning(t *testing.T) {
	s, _ := reviewServer(t)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, []map[string]string{{"key": "public_rate_per_minute", "value": "3"}})
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	if _, err := s.c.DB.Exec(`INSERT INTO public_rate_hits(id,ip,hit_at) VALUES ($1,$2,$3)`, newID(), "192.0.2.1", s.now().Add(-durationMinutes(two))); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan int, 12)
	gate := make(chan struct{})
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/start", nil)
			r.RemoteAddr = "192.0.2.1:1234"
			s.limited(rec, r)
			results <- rec.Code
		}()
	}
	close(gate)
	wg.Wait()
	close(results)
	accepted, limited := 0, 0
	for code := range results {
		switch code {
		case http.StatusOK:
			accepted++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Errorf("rate returned %d", code)
		}
	}
	if accepted != 3 || limited != 9 {
		t.Fatalf("atomic rate: accepted=%d limited=%d", accepted, limited)
	}
	var n int
	if err := s.c.DB.QueryRow(`SELECT count(*) FROM public_rate_hits`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("old rate rows not pruned: %d", n)
	}
}

func TestReviewOutageWatchInterval(t *testing.T) {
	s, _ := reviewServer(t)
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	s.c.Now = func() time.Time { return now }
	var notices atomic.Int32
	var notifyFails atomic.Bool
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/settings") {
			writeJSON(w, http.StatusOK, []map[string]string{{"key": "payment_outage_hours", "value": "24"}, {"key": "payment_outage_alert_window_hours", "value": "12"}})
			return
		}
		if notifyFails.Load() {
			http.Error(w, "Synthetic notification failure", http.StatusBadGateway)
			return
		}
		notices.Add(1)
		writeJSON(w, http.StatusCreated, map[string]any{"id": newID()})
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	ctx := context.Background()
	check := func(want int) {
		t.Helper()
		if err := s.watchOutage(ctx); err != nil {
			t.Fatal(err)
		}
		if int(notices.Load()) != want {
			t.Fatalf("notifications=%d want=%d", notices.Load(), want)
		}
	}
	check(0)
	lead := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO leads(id,source,step_reached,created_at,updated_at) VALUES ($1,'public','booking',$2,$2)`, lead, now); err != nil {
		t.Fatal(err)
	}
	add := func(at time.Time, ok any) {
		t.Helper()
		if _, err := s.c.DB.Exec(`INSERT INTO card_attempts(id,lead_id,attempted_at,succeeded_at) VALUES ($1,$2,$3,$4)`, newID(), lead, at, ok); err != nil {
			t.Fatal(err)
		}
	}
	add(now, nil)
	check(0)
	add(now.Add(-durationMinutes(25*sixty)), nil)
	check(1)
	// Repeated and concurrent checks in the configured window send once.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.watchOutage(ctx) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	check(1)
	// A shorter named alert window allows a reminder before another 24 hours.
	now = now.Add(12 * time.Hour)
	add(now, nil)
	notifyFails.Store(true)
	if err := s.watchOutage(ctx); err == nil {
		t.Fatal("notification failure was hidden")
	}
	notifyFails.Store(false)
	check(2)
	check(2)
	add(now, now)
	check(2)
	if _, err := s.c.DB.Exec(`DELETE FROM card_attempts WHERE attempted_at >= $1`, now.Add(-durationMinutes(24*sixty))); err != nil {
		t.Fatal(err)
	}
	check(2)
}

func TestReviewSigningKeyIsolationAndCSRF(t *testing.T) {
	s, c := reviewServer(t)
	c.Admin.Must(http.StatusOK, http.MethodPut, "/api/v1/modules/intake/settings", map[string]string{"public_flow_enabled": "true"})
	tok, err := s.issueStep("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := modulekit.VerifyStepToken([]byte(s.c.WebhookSecret), tok, s.now()); err == nil {
		t.Fatal("webhook key can verify a public token")
	}
	csrf, err := s.csrfFor(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		token, csrf string
		want        bool
	}{{tok, csrf, true}, {tok, "present", false}, {tok, "", false}} {
		raw, _ := json.Marshal(map[string]string{"step_token": tc.token, "csrf": tc.csrf})
		r := httptest.NewRequest(http.MethodPost, "/api/public/step", strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(modulekit.PublicCSRFPassHeader, "present")
		if got := s.csrfOK(httptest.NewRecorder(), r); got != tc.want {
			t.Fatalf("CSRF %v want %v", got, tc.want)
		}
	}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	s.c.WebhookSecret = ""
	if _, err := s.issueStep(""); err == nil {
		t.Fatal("served tokens without a signing key")
	}
}

func TestReviewEventActionsAndDedupe(t *testing.T) {
	s, c := reviewServer(t)
	if err := s.Seed(context.Background()); err != nil {
		t.Fatal(err)
	}
	var version string
	if err := s.c.DB.QueryRow(`SELECT id FROM form_versions LIMIT 1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	send := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO form_sends(id,matter_id,contact_id,form_version_id,state,created_at,updated_at) VALUES ($1,$2,$3,$4,'sent',$5,$5)`, send, c.Open, c.ClientContact, version, s.now()); err != nil {
		t.Fatal(err)
	}
	deliver := func(id, action, record, matter string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"id": id, "type": action, "record_type": "matter", "record_id": record, "matter_id": matter})
		r := httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(string(raw)))
		r.Header = modulekit.SignWebhookHeaders(s.c.WebhookSecret, s.now(), raw)
		rec := httptest.NewRecorder()
		s.events(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("event %d %s", rec.Code, rec.Body.String())
		}
	}
	ev := newID()
	deliver(ev, "matter.closed", c.Open, c.Open)
	deliver(ev, "matter.closed", c.Open, c.Open)
	var state string
	if err := s.c.DB.QueryRow(`SELECT state FROM form_sends WHERE id=$1`, send).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "closed" {
		t.Fatal("matter.closed did not close send")
	}
	view, err := s.sendView(context.Background(), send, viewer{UserID: c.Staff.ID, Roles: []string{"staff"}, Token: c.ContextFor(coretest.Staff, ID, c.Open)}, false)
	if err != nil {
		t.Fatal(err)
	}
	if view["editable"] != false {
		t.Fatal("closed send remained editable")
	}
	var count int
	if err := s.c.DB.QueryRow(`SELECT count(*) FROM received_events WHERE id=$1`, ev).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("event was not deduped")
	}
	up, err := s.stageUpload(context.Background(), c.ContextFor(coretest.Staff, ID, c.Open), "sample.pdf", "application/pdf", c.Open, []byte("%PDF-1.4\n%%EOF\n"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := s.publishFile(context.Background(), c.ContextFor(coretest.Staff, ID, c.Open), up, "sample.pdf", c.Open, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.c.DB.Exec(`INSERT INTO uploads(id,send_id,file_id,question_id,created_by,created_at) VALUES ($1,$2,$3,'papers',$4,$5)`, newID(), send, file, c.Client.ID, s.now()); err != nil {
		t.Fatal(err)
	}
	fileJSON, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	answer := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO answers(id,send_id,question_id,state,value_json,created_at,updated_at) VALUES ($1,$2,'papers','answered',$3,$4,$4)`, answer, send, string(fileJSON), s.now()); err != nil {
		t.Fatal(err)
	}
	trashEvent := newID()
	deliver(trashEvent, "file.trashed", file, "")
	var value, answerState string
	if err := s.c.DB.QueryRow(`SELECT value_json,state FROM answers WHERE id=$1`, answer).Scan(&value, &answerState); err != nil {
		t.Fatal(err)
	}
	if value != "" || answerState != "skipped" {
		t.Fatal("file.trashed left the answer file reference")
	}
	if _, err := s.c.DB.Exec(`UPDATE answers SET value_json='"replacement"',state='answered' WHERE id=$1`, answer); err != nil {
		t.Fatal(err)
	}
	// Both an identical delivery and a second event for the old file preserve a replacement.
	deliver(trashEvent, "file.trashed", file, "")
	deliver(newID(), "file.trashed", file, "")
	if err := s.c.DB.QueryRow(`SELECT value_json FROM answers WHERE id=$1`, answer).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != `"replacement"` {
		t.Fatal("delayed trash event cleared a replacement")
	}
	if err := s.c.DB.QueryRow(`SELECT count(*) FROM uploads WHERE file_id=$1`, file).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("file.trashed left upload row")
	}
}

func TestReviewFirmZoneService(t *testing.T) {
	s, c := reviewServer(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]string{"value": "America/Chicago"})
	zone, err := s.firmZone(context.Background(), "")
	if err != nil || zone != "America/Chicago" {
		t.Fatalf("service firm zone: %q %v", zone, err)
	}
}

func TestReviewUploadDeleteCoreErrorKeepsRow(t *testing.T) {
	s, c := reviewServer(t)
	if err := s.Seed(context.Background()); err != nil {
		t.Fatal(err)
	}
	var version string
	if err := s.c.DB.QueryRow(`SELECT id FROM form_versions LIMIT 1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	send := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO form_sends(id,matter_id,contact_id,form_version_id,state,created_at,updated_at) VALUES ($1,$2,$3,$4,'sent',$5,$5)`, send, c.Open, c.ClientContact, version, s.now()); err != nil {
		t.Fatal(err)
	}
	tok := c.ContextFor(coretest.Staff, ID, c.Open)
	up, err := s.stageUpload(context.Background(), tok, "sample.pdf", "application/pdf", c.Open, []byte("%PDF-1.4\n%%EOF\n"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := s.publishFile(context.Background(), tok, up, "sample.pdf", c.Open, true)
	if err != nil {
		t.Fatal(err)
	}
	id := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO uploads(id,send_id,file_id,question_id,created_by,created_at) VALUES ($1,$2,$3,'papers',$4,$5)`, id, send, file, c.Client.ID, s.now()); err != nil {
		t.Fatal(err)
	}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/matters/" + c.Open:
			writeJSON(w, http.StatusOK, map[string]string{"id": c.Open})
		case "/api/v1/me":
			writeJSON(w, http.StatusOK, map[string]string{"id": c.Client.ID, "linked_contact_id": c.ClientContact})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]string{"code": "unavailable"})
		}
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	req := httptest.NewRequest(http.MethodDelete, "/api/uploads/"+id, nil)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	s.deleteUploadAPI(rec, req, viewer{UserID: c.Client.ID, Roles: []string{"client"}, Token: newID()})
	if rec.Code < 400 {
		t.Fatalf("core trash error was hidden: %d", rec.Code)
	}
	var n int
	if err := s.c.DB.QueryRow(`SELECT count(*) FROM uploads WHERE id=$1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("core trash failure removed the local row")
	}
}

// The core does each step and its answer is lost on the way back. Sending the step again
// goes on from there, and the document ends up on the matter once.
func TestReviewUploadSurvivesLostAnswers(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	if err := s.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	var version string
	if err := s.c.DB.QueryRow(`SELECT v.id FROM form_versions v WHERE v.definition::text LIKE '%"papers"%' LIMIT 1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	send := newID()
	if _, err := s.c.DB.Exec(`INSERT INTO form_sends(id,matter_id,contact_id,form_version_id,state,created_at,updated_at) VALUES ($1,$2,$3,$4,'sent',$5,$5)`, send, c.Open, c.ClientContact, version, s.now()); err != nil {
		t.Fatal(err)
	}
	core, err := url.Parse(s.c.Core)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(core)
	lost := map[string]bool{}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step := r.Method + " " + r.URL.Path
		drop := (r.Method == http.MethodPut || r.Method == http.MethodPost) && (strings.HasPrefix(r.URL.Path, "/api/v1/file-uploads/") || r.URL.Path == "/api/v1/files") && !lost[step]
		if !drop {
			proxy.ServeHTTP(w, r)
			return
		}
		lost[step] = true
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, r)
		if !success(rec.Code) {
			t.Errorf("%s: %d %s", step, rec.Code, rec.Body)
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "unavailable"})
	}))
	defer front.Close()
	s.c.Core = front.URL
	who := viewer{UserID: c.Client.ID, Roles: []string{"client"}, Token: c.ContextFor(coretest.ClientRole, ID, c.Open)}
	do := func(h func(http.ResponseWriter, *http.Request, viewer), upload, query, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/x"+query, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", send)
		req.SetPathValue("upload_id", upload)
		rec := httptest.NewRecorder()
		h(rec, req, who)
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	const data = "%PDF-1.4\n%%EOF\n"
	code, out := do(s.startUploadAPI, "", "", `{"question_id":"papers","file_name":"sample.pdf","size_bytes":`+strconv.Itoa(len(data))+`}`)
	if code != http.StatusCreated {
		t.Fatal(code, out)
	}
	up := out["upload_id"].(string)
	if code, out = do(s.uploadPartAPI, up, "?offset=0", data); code < 500 {
		t.Fatal("the lost answer wasn't lost", code, out)
	}
	for _, why := range []string{"the core had it", "the page didn't hear"} {
		if code, out = do(s.uploadPartAPI, up, "?offset=0", data); code != http.StatusOK || out["next_offset"] != float64(len(data)) {
			t.Fatal(why, code, out)
		}
	}
	var file any
	for try := 0; try < 4; try++ {
		if code, out = do(s.finishUploadAPI, up, "", `{}`); code == http.StatusCreated {
			if file != nil && file != out["file_id"] {
				t.Fatal("a second file was made", file, out)
			}
			file = out["file_id"]
		} else if code < 500 {
			t.Fatal(code, out)
		}
	}
	if len(lost) != 3 || file == nil {
		t.Fatal(lost, file)
	}
	var rows int
	if err := s.c.DB.QueryRow(`SELECT count(*) FROM uploads WHERE send_id=$1`, send).Scan(&rows); err != nil || rows != 1 {
		t.Fatal(rows, err)
	}
	answers, err := s.loadAnswers(ctx, send)
	if err != nil || answers.Get("papers").StringValue() != file {
		t.Fatal(answers, err)
	}
}

func TestReviewConcurrentSlotHold(t *testing.T) {
	s, _ := reviewServer(t)
	start := s.now().Add(durationMinutes(sixty))
	var wg sync.WaitGroup
	gate := make(chan struct{})
	results := make(chan error, 2)
	for _, owner := range []string{"lead-a", "lead-b"} {
		wg.Add(1)
		go func(owner string) {
			defer wg.Done()
			<-gate
			results <- s.holdSlot(context.Background(), owner, start, 30)
		}(owner)
	}
	close(gate)
	wg.Wait()
	close(results)
	success, refused := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if ie, ok := err.(*inputError); ok && ie.Code == "slot_unavailable" {
			refused++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || refused != 1 {
		t.Fatalf("holds succeeded=%d refused=%d", success, refused)
	}
}

// Availability, firm settings, writes, context checks and FKs all use the
// composed core and real Postgres, including the firm-zone service read.
func TestReviewAtomicPublicWithCoreFirmZone(t *testing.T) {
	s, c := reviewServer(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.consult_fee_cents", map[string]any{"value": 15000})
	c.Admin.Must(http.StatusOK, "PUT", "/api/v1/modules/intake/settings", map[string]string{"public_flow_enabled": "true", "public_rate_per_minute": "1000"})
	handler := s.Handler()
	do := func(path string, body map[string]any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Error(err)
			return httptest.NewRecorder()
		}
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec
	}
	type session struct{ lead, token, csrf string }
	create := func() session {
		t.Helper()
		token, err := s.issueStep("")
		if err != nil {
			t.Fatal(err)
		}
		csrf, err := s.csrfFor(context.Background(), token)
		if err != nil {
			t.Fatal(err)
		}
		r := do("/api/public/lead", map[string]any{"step_token": token, "csrf": csrf, "consent": true, "first_name": "Avery", "last_name": "Sample", "email": newID() + "@example.test", "phone": "+15555550123", "practice_area_id": c.PracticeArea})
		var out map[string]any
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil || r.Code != http.StatusCreated {
			t.Fatalf("lead %d %s", r.Code, r.Body.String())
		}
		return session{lead: out["lead_id"].(string), token: out["step_token"].(string), csrf: out["csrf"].(string)}
	}
	sessions := []session{create(), create()}
	offered, err := s.offerSlots(context.Background(), "", false, "", "in_person")
	if err != nil || len(offered) == 0 {
		t.Fatalf("slots %v", err)
	}
	pick := offered[0]
	var wg sync.WaitGroup
	gate := make(chan struct{})
	results := make([]*httptest.ResponseRecorder, 2)
	for i := range sessions {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-gate
			p := sessions[i]
			results[i] = do("/api/public/book", map[string]any{"step_token": p.token, "csrf": p.csrf, "lead_id": p.lead, "date": pick.Date, "time": pick.Time, "format": "in_person"})
		}(i)
	}
	close(gate)
	wg.Wait()
	winner := -1
	for i, r := range results {
		if r.Code == http.StatusOK {
			if winner >= 0 {
				t.Fatal("both bookings took the slot")
			}
			winner = i
		} else if r.Code != http.StatusConflict {
			t.Fatalf("booking %d %s", r.Code, r.Body.String())
		}
	}
	if winner < 0 {
		t.Fatalf("no booking succeeded: %s %s", results[0].Body.String(), results[1].Body.String())
	}
	var booked map[string]any
	if err := json.Unmarshal(results[winner].Body.Bytes(), &booked); err != nil {
		t.Fatal(err)
	}
	p := sessions[winner]
	p.token = booked["step_token"].(string)
	p.csrf = booked["csrf"].(string)
	beforeM, beforeE, beforeP := c.Count(`SELECT count(*) FROM core.matters`), c.Count(`SELECT count(*) FROM core.calendar_events`), c.Count(`SELECT count(*) FROM core.payments`)
	gate = make(chan struct{})
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-gate
			results[i] = do("/api/public/pay", map[string]any{"step_token": p.token, "csrf": p.csrf, "lead_id": p.lead, "amount_cents": 15000})
		}(i)
	}
	close(gate)
	wg.Wait()
	success := 0
	for _, r := range results {
		if r.Code == http.StatusOK || r.Code == http.StatusCreated {
			success++
		} else if r.Code != http.StatusConflict {
			t.Fatalf("completion %d %s", r.Code, r.Body.String())
		}
	}
	if success < 1 || c.Count(`SELECT count(*) FROM core.matters`) != beforeM+1 || c.Count(`SELECT count(*) FROM core.calendar_events`) != beforeE+1 || c.Count(`SELECT count(*) FROM core.payments`) != beforeP {
		t.Fatal("public claim duplicated or lost writes")
	}
	var fee string
	if err := s.c.DB.QueryRow(`SELECT fee_status FROM leads WHERE id=$1`, p.lead).Scan(&fee); err != nil {
		t.Fatal(err)
	}
	if fee != "fee due" {
		t.Fatal("unpaid public consult lost fee due")
	}
}

func TestReviewMeetingContractFixture(t *testing.T) {
	s, c := reviewServer(t)
	var refused atomic.Bool
	c.Serve("synthetic-meetings", func(m coretest.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "body", http.StatusBadRequest)
				return
			}
			if err := modulekit.VerifyWebhookHeaders(m.WebhookSecret, r.Header, raw, time.Now(), durationSeconds(webhookSkewSeconds)); err != nil {
				http.Error(w, "signature", http.StatusUnauthorized)
				return
			}
			var envelope struct {
				RequestID string         `json:"request_id"`
				Input     map[string]any `json:"input"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.RequestID == "" || envelope.Input["host_provider_user_id"] != "jordan-testwell" || r.Header.Get(contextHeader) == "" {
				http.Error(w, "contract envelope", http.StatusBadRequest)
				return
			}
			if refused.Load() {
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": map[string]string{"code": "unavailable", "message": "Synthetic provider unavailable"}})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": map[string]string{"join_url": "https://example.test/synthetic-consult", "provider_meeting_id": "synthetic-meeting"}})
		})
	})
	manifest := `id: synthetic-meetings
name: Synthetic meetings fixture
version: "1.0.0"
author: Chariton Media
license: Same as Togavsu
container:
  image: ghcr.io/example/synthetic-meetings
  digest: sha256:4444444444444444444444444444444444444444444444444444444444444444
  port: 8080
permissions:
  - scope: contracts:provide
    reason: Serve the local synthetic meetings contract fixture.
provides:
  - contract: meetings.provider.v1
    operations:
      - name: create_meeting_link
        path: /meeting-link
`
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, _, err := modulekit.BuildInstallable(key, map[string][]byte{modulekit.ManifestFile: []byte(manifest)})
	if err != nil {
		t.Fatal(err)
	}
	c.TrustKey("Synthetic meeting fixture", pub)
	c.Install(signed)
	c.ApproveAll("synthetic-meetings")
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/modules/contract-links", map[string]string{"contract": "meetings.provider.v1", "consumer_id": ID, "provider_id": "synthetic-meetings"})
	ev := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic consult", "kind": "client_meeting", "starts_at": s.now().Format(time.RFC3339), "ends_at": s.now().Add(durationMinutes(30)).Format(time.RFC3339), "matter_id": c.Open})
	body := map[string]any{"calendar_event_id": ev.JSON["id"], "topic": "Consult", "start": s.now().Format(time.RFC3339), "duration_minutes": 30, "host_provider_user_id": "jordan-testwell"}
	tok := c.ContextFor(coretest.Staff, ID, c.Open)
	join, err := s.meetingLink(context.Background(), tok, body)
	if err != nil || join != "https://example.test/synthetic-consult" {
		t.Fatalf("meeting contract %q %v", join, err)
	}
	refused.Store(true)
	// A new request has a new idempotency key; a completed request is never
	// changed into a refusal by the fixture.
	next := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic consult", "kind": "client_meeting", "starts_at": s.now().Format(time.RFC3339), "ends_at": s.now().Add(durationMinutes(30)).Format(time.RFC3339), "matter_id": c.Open})
	body["calendar_event_id"] = next.JSON["id"]
	if _, err := s.meetingLink(context.Background(), tok, body); err == nil {
		t.Fatal("contract error envelope was ignored")
	}
}

// Exercise the stale-check sequence in each booking entry point: A sees an open
// slot, B holds, books and finishes, then A holds and must refuse the calendar hit.
func TestReviewFinishedBookingAfterStaleCheck(t *testing.T) {
	for _, channel := range []string{"phone", "public-book", "public-pay"} {
		t.Run(channel, func(t *testing.T) {
			s, c := reviewServer(t)
			c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.consult_fee_cents", map[string]any{"value": 15000})
			c.Admin.Must(http.StatusOK, "PUT", "/api/v1/modules/intake/settings", map[string]string{"public_flow_enabled": "true", "public_rate_per_minute": "1000"})
			target, err := url.Parse(c.URL)
			if err != nil {
				t.Fatal(err)
			}
			if target.Hostname() != "127.0.0.1" && target.Hostname() != "localhost" {
				t.Fatal("fixture requires localhost")
			}
			var verifyHold atomic.Bool
			owner := newID()
			proxy := httputil.NewSingleHostReverseProxy(target)
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if verifyHold.Load() && r.URL.Path == "/api/v1/calendar-events" {
					var holding bool
					if err := s.c.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM slot_holds WHERE owner=$1)`, owner).Scan(&holding); err != nil {
						t.Error(err)
					}
					if !holding {
						t.Error("A checked the calendar before taking its hold")
					}
				}
				proxy.ServeHTTP(w, r)
			}))
			defer fixture.Close()
			s.c.Core = fixture.URL
			ctx := context.Background()
			tok := c.ContextFor(coretest.Staff, ID, "")
			offered, err := s.offerSlots(ctx, tok, false, "", "in_person")
			if err != nil || len(offered) == 0 {
				t.Fatalf("slots: %v", err)
			}
			pick := offered[0]
			var lead, token, csrf string
			post := func(path string, body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				s.Handler().ServeHTTP(rec, req)
				return rec
			}
			if channel != "phone" {
				token, err = s.issueStep("")
				if err != nil {
					t.Fatal(err)
				}
				csrf, err = s.csrfFor(ctx, token)
				if err != nil {
					t.Fatal(err)
				}
				res := post("/api/public/lead", map[string]any{"step_token": token, "csrf": csrf, "consent": true, "first_name": "Avery", "last_name": "Sample", "email": "a@example.test", "phone": "+15555550124", "practice_area_id": c.PracticeArea})
				if res.Code != http.StatusCreated {
					t.Fatalf("lead: %d %s", res.Code, res.Body.String())
				}
				var out map[string]any
				if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
					t.Fatal(err)
				}
				lead, token, csrf = out["lead_id"].(string), out["step_token"].(string), out["csrf"].(string)
				owner = lead
				if channel == "public-pay" {
					res = post("/api/public/book", map[string]any{"lead_id": lead, "step_token": token, "csrf": csrf, "date": pick.Date, "time": pick.Time, "format": "in_person"})
					if res.Code != http.StatusOK {
						t.Fatalf("book A: %d %s", res.Code, res.Body.String())
					}
					if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
						t.Fatal(err)
					}
					token, csrf = out["step_token"].(string), out["csrf"].(string)
					// An abandoned reservation may expire before payment; simulate its removal.
					if err := s.releaseSlot(ctx, lead); err != nil {
						t.Fatal(err)
					}
				}
			}
			// A performs the pre-hold check used by the old implementation.
			if err := s.slotAllowed(ctx, tok, pick.Date, pick.Time, "in_person", false, ""); err != nil {
				t.Fatal(err)
			}
			b := phoneRequest{IdempotencyKey: newID(), First: "Avery", Last: "Sample", Email: "b@example.test", Phone: "+15555550123", PracticeAreaID: c.PracticeArea, Method: "check", Date: pick.Date, Time: pick.Time, Format: "in_person"}
			before := c.Count(`SELECT count(*) FROM core.matters`)
			if _, err := s.takeCall(ctx, viewer{Token: tok, UserID: c.Staff.ID, Roles: []string{"staff"}}, b); err != nil {
				t.Fatal(err)
			}
			var held int
			if err := s.c.DB.QueryRow(`SELECT count(*) FROM slot_holds`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != 0 {
				t.Fatal("finished B kept its hold")
			}
			verifyHold.Store(true)
			if channel == "phone" {
				a := b
				a.IdempotencyKey = owner
				a.Email = "a@example.test"
				a.Phone = "+15555550124"
				_, err = s.takeCall(ctx, viewer{Token: tok, UserID: c.Staff.ID, Roles: []string{"staff"}}, a)
				var refusal *inputError
				if !errors.As(err, &refusal) || refusal.Code != "slot_unavailable" {
					t.Fatalf("A: %v", err)
				}
			} else {
				path := "/api/public/book"
				if channel == "public-pay" {
					path = "/api/public/pay"
				}
				res := post(path, map[string]any{"lead_id": lead, "step_token": token, "csrf": csrf, "date": pick.Date, "time": pick.Time, "format": "in_person"})
				if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"code":"slot_unavailable"`) {
					t.Fatalf("A: %d %s", res.Code, res.Body.String())
				}
			}
			if c.Count(`SELECT count(*) FROM core.matters`) != before+1 {
				t.Fatal("A wrote another matter")
			}
			if err := s.c.DB.QueryRow(`SELECT count(*) FROM slot_holds`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != 0 {
				t.Fatal("refused A leaked its hold")
			}
		})
	}
}

func TestReviewPhoneClaimReleasesConnection(t *testing.T) {
	s, _ := reviewServer(t)
	s.c.DB.SetMaxOpenConns(1)
	ctx := context.Background()
	key := newID()
	var checked atomic.Bool
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if checked.CompareAndSwap(false, true) {
			if s.c.DB.Stats().InUse != 0 {
				t.Error("phone kept a database connection during the core call")
			}
			tx, err := s.c.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Error(err)
				http.Error(w, "db", http.StatusInternalServerError)
				return
			}
			var unlocked bool
			err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`, "intake-call:"+key).Scan(&unlocked)
			tx.Rollback()
			if err != nil || !unlocked {
				t.Errorf("phone lock not released: %v %v", unlocked, err)
			}
			_, err = s.takeCall(ctx, viewer{}, phoneRequest{IdempotencyKey: key})
			var refusal *inputError
			if !errors.As(err, &refusal) || refusal.Code != "call_processing" {
				t.Errorf("duplicate claim: %v", err)
			}
		}
		http.Error(w, "Synthetic core failure", http.StatusServiceUnavailable)
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	_, err := s.takeCall(ctx, viewer{}, phoneRequest{IdempotencyKey: key, First: "Avery", Last: "Sample", Email: "a@example.test", Phone: "+15555550123", PracticeAreaID: newID()})
	if err == nil || !checked.Load() {
		t.Fatal("core failure path was not exercised")
	}
	// Failure releases the durable claim; a retry may resume without a timeout.
	if err := s.claimCall(ctx, key); err != nil {
		t.Fatalf("claim left after failure: %v", err)
	}
	if err := s.releaseCall(ctx, key); err != nil {
		t.Fatal(err)
	}
}

func TestReviewHomeStorageErrors(t *testing.T) {
	s, _ := reviewServer(t)
	ctx := context.Background()
	if err := s.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"leads", "form_sends", "answer_edits"} {
		t.Run(table, func(t *testing.T) {
			if _, err := s.c.DB.Exec(`ALTER TABLE ` + table + ` RENAME TO unavailable_home_table`); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := s.c.DB.Exec(`ALTER TABLE unavailable_home_table RENAME TO ` + table); err != nil {
					t.Fatal(err)
				}
			}()
			for _, page := range []bool{false, true} {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/home", nil)
				if page {
					s.homePage(rec, req, viewer{})
				} else {
					s.homeAPI(rec, req, viewer{})
				}
				if rec.Code != http.StatusBadGateway {
					t.Fatalf("home page=%v hid %s error: %d", page, table, rec.Code)
				}
			}
		})
	}
	// A malformed row must also return its scan error instead of partial results.
	if _, err := s.c.DB.Exec(`ALTER TABLE leads RENAME TO original_leads`); err != nil {
		t.Fatal(err)
	}
	defer func() { s.c.DB.Exec(`DROP VIEW leads`); s.c.DB.Exec(`ALTER TABLE original_leads RENAME TO leads`) }()
	_, err := s.c.DB.Exec(`CREATE VIEW leads AS SELECT NULL::text AS id,'public'::text AS source,'lead'::text AS step_reached,now() AS created_at,NULL::text AS matter_id,'fee due'::text AS fee_status,'[]'::text AS conflict_hits_json`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.recentLeads(ctx, viewer{}); err == nil {
		t.Fatal("recentLeads hid a scan error")
	}
}

func TestReviewMatterIDPathEscaped(t *testing.T) {
	id := "sample/matter?include=all#fragment"
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v1/matters/"+url.PathEscape(id) || r.URL.RawQuery != "" {
			t.Errorf("matter ID changed the request path or query: %s", r.RequestURI)
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": id})
	}))
	defer fake.Close()
	if err := New(Config{Core: fake.URL}).matterVisible(context.Background(), "", id); err != nil {
		t.Fatal(err)
	}
}

// A process may die after committing its claim, before starting work, after a
// partial core write, or after completion but before deleting the claim. Recovery
// uses the same key immediately, without advancing a clock or expiring anything.
func TestReviewPhoneStaleClaimAfterRestart(t *testing.T) {
	for _, stage := range []string{"before_work", "partial_write", "completed"} {
		t.Run(stage, func(t *testing.T) {
			s, c := reviewServer(t)
			ctx := context.Background()
			tok := c.ContextFor(coretest.Staff, ID, "")
			v := viewer{Token: tok, UserID: c.Staff.ID, Roles: []string{"staff"}}
			in := phoneRequest{IdempotencyKey: newID(), First: "Avery", Last: "Sample", Email: "avery@example.test", Phone: "+15555550123", PracticeAreaID: c.PracticeArea, Method: "pro_bono"}
			before := c.Count(`SELECT count(*) FROM core.matters`)
			var originalMatter string
			if stage == "partial_write" {
				contact, err := s.createContact(ctx, tok, in.IdempotencyKey+":contact", in.First, in.Last)
				if err != nil {
					t.Fatal(err)
				}
				matter, err := s.createMatter(ctx, tok, in.IdempotencyKey+":matter", "Avery Sample", c.PracticeArea, s.today(ctx, tok))
				if err != nil {
					t.Fatal(err)
				}
				originalMatter = matter.ID
				if _, err := s.c.DB.Exec(`INSERT INTO call_progress(idempotency_key,contact_id,matter_id) VALUES ($1,$2,$3)`, in.IdempotencyKey, contact.ID, matter.ID); err != nil {
					t.Fatal(err)
				}
			} else if stage == "completed" {
				out, err := s.takeCall(ctx, v, in)
				if err != nil {
					t.Fatal(err)
				}
				originalMatter = out["matter_id"].(string)
			}
			// This is the durable state left by a killed process. The restarted
			// server has the same database, credentials and clock.
			if _, err := s.c.DB.Exec(`INSERT INTO call_claims(idempotency_key) VALUES ($1)`, in.IdempotencyKey); err != nil {
				t.Fatal(err)
			}
			restarted := New(s.c)
			out, err := restarted.takeCall(ctx, v, in)
			if err != nil {
				t.Fatalf("restart retry: %v", err)
			}
			if originalMatter != "" && out["matter_id"] != originalMatter {
				t.Fatal("restart retry replaced the original matter")
			}
			for i := 0; i < 2; i++ {
				again, err := restarted.takeCall(ctx, v, in)
				if err != nil || again["matter_id"] != out["matter_id"] {
					t.Fatalf("replay: %v %v", again, err)
				}
			}
			if c.Count(`SELECT count(*) FROM core.matters`) != before+1 {
				t.Fatal("restart retry duplicated or lost the matter")
			}
			var claims, calls int
			if err := s.c.DB.QueryRow(`SELECT count(*) FROM call_claims WHERE idempotency_key=$1`, in.IdempotencyKey).Scan(&claims); err != nil {
				t.Fatal(err)
			}
			if err := s.c.DB.QueryRow(`SELECT count(*) FROM intake_calls WHERE idempotency_key=$1`, in.IdempotencyKey).Scan(&calls); err != nil {
				t.Fatal(err)
			}
			if claims != 0 || calls != 1 {
				t.Fatalf("claims=%d calls=%d", claims, calls)
			}
		})
	}
}

func TestReviewPhoneConcurrentClaimsAndFailedCleanup(t *testing.T) {
	s, _ := reviewServer(t)
	ctx := context.Background()
	key := newID()
	gate := make(chan struct{})
	results := make(chan error, 12)
	var wg sync.WaitGroup
	for i := 0; i < cap(results); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			results <- s.claimCall(ctx, key)
		}()
	}
	close(gate)
	wg.Wait()
	close(results)
	claimed := 0
	for err := range results {
		if err == nil {
			claimed++
			continue
		}
		var refusal *inputError
		if !errors.As(err, &refusal) || refusal.Code != "call_processing" {
			t.Fatalf("competing claim: %v", err)
		}
	}
	if claimed != 1 {
		t.Fatalf("successful concurrent claims=%d", claimed)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.releaseCall(cancelled, key); err == nil {
		t.Fatal("cleanup unexpectedly succeeded with a cancelled context")
	}
	if err := s.claimCall(ctx, key); err != nil {
		t.Fatalf("failed cleanup blocked immediate recovery: %v", err)
	}
	if err := s.releaseCall(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := s.claimCall(cancelled, key); err == nil {
		t.Fatal("claim unexpectedly succeeded with a cancelled context")
	}
	if err := s.claimCall(ctx, key); err != nil {
		t.Fatalf("failed acquisition leaked the active guard: %v", err)
	}
	if err := s.releaseCall(ctx, key); err != nil {
		t.Fatal(err)
	}
}

func TestReviewTimestampedEvents(t *testing.T) {
	now := time.Now().UTC()
	secret := newID()
	body := []byte(`{"id":"synthetic-event","action":"matter.closed","record_id":"synthetic-matter"}`)
	server := New(Config{WebhookSecret: secret, Now: func() time.Time { return now }})
	for _, name := range []string{"valid", "legacy", "tampered_body", "expired", "future", "mismatched_timestamp", "tampered_signature"} {
		t.Run(name, func(t *testing.T) {
			at := now
			if name == "expired" {
				at = now.Add(-durationSeconds(webhookSkewSeconds + one))
			} else if name == "future" {
				at = now.Add(durationSeconds(webhookSkewSeconds + one))
			}
			headers := modulekit.SignWebhookHeaders(secret, at, body)
			raw := string(body)
			want := http.StatusUnauthorized
			switch name {
			case "valid":
				want = http.StatusOK
			case "legacy":
				headers = make(http.Header)
				headers.Set(modulekit.SignatureHeader, modulekit.SignWebhook(secret, at, body))
				want = http.StatusOK
			case "tampered_body":
				raw += " "
			case "mismatched_timestamp":
				headers.Set(modulekit.TimestampHeader, "0")
			case "tampered_signature":
				headers.Set(modulekit.SignatureHeader, modulekit.SignTimestampedWebhook(newID(), at, body))
			}
			r := httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(raw))
			r.Header = headers
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, r)
			if rec.Code != want {
				t.Fatalf("event status=%d want=%d", rec.Code, want)
			}
		})
	}
}

func TestReviewPhoneClaimsAcrossInstancesAndSessionDeath(t *testing.T) {
	s, _ := reviewServer(t)
	s.c.DB.SetMaxOpenConns(1)
	ctx := context.Background()
	key := newID()
	if err := s.claimCall(ctx, key); err != nil {
		t.Fatal(err)
	}
	defer s.releaseCall(ctx, key)
	other := New(s.c)
	err := other.claimCall(ctx, key)
	var refusal *inputError
	if !errors.As(err, &refusal) || refusal.Code != "call_processing" {
		t.Fatalf("another live instance reclaimed the call: %v", err)
	}
	var claims int
	if err := s.c.DB.QueryRow(`SELECT count(*) FROM call_claims WHERE idempotency_key=$1`, key).Scan(&claims); err != nil || claims != 1 {
		t.Fatalf("active durable claim: %d %v", claims, err)
	}
	// Simulate the database session disconnect on process death. The durable
	// row remains, and the replacement instance must recover it immediately.
	lease, _ := s.calls.Load(key)
	if err := lease.(*pgx.Conn).Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := other.claimCall(ctx, key); err != nil {
		t.Fatalf("disconnected owner blocked restart: %v", err)
	}
	if err := other.releaseCall(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := s.c.DB.QueryRow(`SELECT count(*) FROM call_claims WHERE idempotency_key=$1`, key).Scan(&claims); err != nil || claims != 0 {
		t.Fatalf("recovered durable claim: %d %v", claims, err)
	}
}
