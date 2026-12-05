package acceptance

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Real core commits the chosen write; only its response is lost. Zone failures
// are limited to opened_on's first resolution, after the booking recheck.
type fixPass4Transport struct {
	losePath       string
	lose           atomic.Bool
	zoneRead       atomic.Int32
	fallbackAt     atomic.Int32
	zoneFallback   atomic.Bool
	calendarStatus atomic.Int32
	mu             sync.Mutex
	bodies         map[string][][]byte
}

func (f *fixPass4Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/firm-profile" {
		n := f.zoneRead.Add(1)
		if n == f.fallbackAt.Load() {
			f.zoneFallback.Store(true)
			return pass4Response(r, http.StatusServiceUnavailable), nil
		}
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/settings/firm.time_zone" && f.zoneFallback.CompareAndSwap(true, false) {
		return pass4Response(r, http.StatusServiceUnavailable), nil
	}
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/calendar-events/") && f.calendarStatus.Load() != 0 {
		return pass4Response(r, int(f.calendarStatus.Load())), nil
	}
	key := r.Header.Get("Idempotency-Key")
	if key != "" && r.Body != nil {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		f.mu.Lock()
		if f.bodies == nil {
			f.bodies = map[string][][]byte{}
		}
		f.bodies[key] = append(f.bodies[key], raw)
		f.mu.Unlock()
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && r.Method == http.MethodPost && r.URL.Path == f.losePath && resp.StatusCode < http.StatusBadRequest && f.lose.CompareAndSwap(true, false) {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return pass4Response(r, http.StatusServiceUnavailable), nil
	}
	return resp, err
}
func pass4Response(r *http.Request, status int) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"unavailable","detail":"Synthetic read/write response outage"}`)), Request: r}
}
func (f *fixPass4Transport) sameBody(t *testing.T, key string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	bodies := f.bodies[key]
	if len(bodies) < 2 {
		t.Fatalf("no retry for %s: %q", key, bodies)
	}
	for _, b := range bodies[1:] {
		if !bytes.Equal(b, bodies[0]) {
			t.Fatalf("body changed for %s: %q", key, bodies)
		}
	}
}

func TestFixPass4PaidPublicMatterRetry(t *testing.T) {
	for _, scenario := range []string{"midnight", "UTC fallback"} {
		t.Run(scenario, func(t *testing.T) {
			// Cross Friday into Saturday so the earliest standard booking keeps
			// its five-business-day lead time while the opening date changes.
			now := time.Date(2026, 3, 6, 23, 59, 0, 0, chicago())
			k := newKitAt(t, now)
			transport := &fixPass4Transport{losePath: "/api/v1/matters"}
			k.coreHTTP = &http.Client{Transport: transport}
			k.Install(k.signed)
			k.ApproveAll("intake")
			k.firm()
			k.enablePublic()
			ctl := &payCtl{}
			k.installProcessor(ctl)
			p := k.public("SyntheticPass4/2026")
			p.start()
			lead := k.str(k.want(p.lead(k.email("retry-date"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
			k.publicBook(p, lead)
			// Payment and hold rechecks resolve the zone three times, then
			// openingDate resolves the first opening date. Fail both profile/setting routes there.
			transport.zoneRead.Store(0)
			if scenario == "UTC fallback" {
				transport.fallbackAt.Store(4)
			}
			transport.lose.Store(true)
			beforeM, beforeP := k.matters(), k.payments()
			token := fakeCardToken(t)
			body := reviewFixPay(p, lead, token)
			failed := k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusConflict)
			if k.code(failed) != "payment_continuation_pending" || ctl.processor.Charges() != 1 {
				t.Fatalf("did not retain paid continuation: %s", failed.Body)
			}
			if scenario == "UTC fallback" {
				if !transport.lose.Load() || k.moduleCount(`SELECT count(*) FROM continuation_openings WHERE workflow_key=$1`, "public:"+lead) != 0 || k.matters() != beforeM {
					t.Fatalf("zone outage saved a fallback date or attempted a matter: %s", failed.Body)
				}
				transport.fallbackAt.Store(0)
				*k.clock = now.Add(2 * time.Minute)
				k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusConflict)
			}
			if transport.lose.Load() {
				t.Fatal("did not lose the paid matter response")
			}
			expected := k.clock.In(chicago()).Format(time.DateOnly)
			opened := k.moduleString(`SELECT opened_on::text FROM continuation_openings WHERE workflow_key=$1`, "public:"+lead)
			if opened != expected {
				t.Fatalf("first attempt opened_on=%s want %s; zone reads=%d", opened, expected, transport.zoneRead.Load())
			}
			transport.fallbackAt.Store(0)
			if scenario == "midnight" {
				*k.clock = now.Add(2 * time.Minute)
			}
			// Retry without a token under changed fees.
			k.setSetting("consult_fees_json", `{"`+k.PracticeArea+`":25000}`)
			delete(body, "payment_token")
			paid := k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusCreated)
			k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusOK)
			matter := k.str(paid, "matter_id")
			got := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil)
			if got.JSON["opened_on"] != expected || paid.JSON["paid"] != true || ctl.processor.Charges() != 1 || k.matters() != beforeM+1 || k.payments() != beforeP+1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 {
				t.Fatalf("retry failed or duplicated: %s / %s", paid.Body, got.Body)
			}
			transport.sameBody(t, lead+":matter")
			if k.moduleCount(`SELECT count(*) FROM retry_requests WHERE derived_json LIKE '%' || $1 || '%'`, token) != 0 {
				t.Fatal("hosted token persisted in request snapshots")
			}
		})
	}
}

func TestFixPass4UnpaidRetryAfterProcessorLink(t *testing.T) {
	k := newKit(t)
	transport := &fixPass4Transport{losePath: "/api/v1/events"}
	k.coreHTTP = &http.Client{Transport: transport}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	p := k.public("SyntheticPass4Fee/2026")
	p.start()
	lead := k.str(k.want(p.lead(k.email("fee-retry"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	k.publicBook(p, lead)
	body := map[string]any{"step_token": p.tok, "lead_id": lead, "amount_cents": feeCents}
	transport.lose.Store(true)
	k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusBadGateway)
	if transport.lose.Load() {
		t.Fatal("timeline response not lost")
	}
	ctl := &payCtl{}
	k.installProcessor(ctl)
	k.setSetting("consult_fees_json", `{"`+k.PracticeArea+`":25000}`)
	result := k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusCreated)
	k.want(p.do("POST", "/p/intake/api/public/pay", body), http.StatusOK)
	if result.JSON["paid"] != false || result.JSON["payment_method"] != "unpaid" || ctl.processor.Charges() != 0 || k.moduleCount(`SELECT count(*) FROM card_intents`) != 0 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1`, lead) != 1 {
		t.Fatalf("unpaid retry changed payment terms: %s", result.Body)
	}
	if k.Count(`SELECT count(*) FROM core.events WHERE matter_id=$1 AND summary='Public intake booked; consult fee due'`, k.str(result, "matter_id")) != 1 {
		t.Fatal("fee-due timeline missing or duplicated")
	}
	transport.sameBody(t, lead+":booked")
}

func TestFixPass4LeadCalendarReadFailure(t *testing.T) {
	k := newKit(t)
	transport := &fixPass4Transport{}
	k.coreHTTP = &http.Client{Transport: transport}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	lead, book := fixPass3Booking(t, k, "public")
	k.want(book(), http.StatusCreated)
	for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			transport.calendarStatus.Store(int32(status))
			view := k.want(k.do(coretest.Staff, "GET", "/api/leads/"+lead, "", nil), http.StatusOK)
			if view.JSON["lead_id"] != lead || view.JSON["matter_id"] == "" || view.JSON["video_join_url"] != nil || view.JSON["video_message"] != "Calendar details are unavailable. Try again later." {
				t.Fatalf("bad degraded lead: %s", view.Body)
			}
			page := k.want(k.do(coretest.Staff, "GET", "/lead?lead="+lead, "", nil), http.StatusOK)
			if !strings.Contains(page.Body, "Calendar details are unavailable. Try again later.") || !strings.Contains(page.Body, lead) {
				t.Fatalf("degraded lead page: %s", page.Body)
			}
		})
	}
	// Linked record access still takes precedence over calendar degradation.
	transport.calendarStatus.Store(0)
	matter := k.moduleString(`SELECT matter_id FROM leads WHERE id=$1`, lead)
	k.Wall(matter, k.Attorney)
	k.want(k.do(coretest.Staff, "GET", "/api/leads/"+lead, "", nil), http.StatusNotFound)
}
