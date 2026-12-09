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

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Commit the timeline write in real core, then return a synthetic transient 503.
// The retry must replay the same body after phone has filled the live location.
type fixPass3TimelineTransport struct {
	fail   atomic.Bool
	mu     sync.Mutex
	bodies [][]byte
}

func (f *fixPass3TimelineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	key := r.Header.Get("Idempotency-Key")
	timeline := r.Method == http.MethodPost && r.URL.Path == "/api/v1/events" && (strings.HasSuffix(key, ":timeline") || strings.HasSuffix(key, ":booked"))
	if timeline {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		f.mu.Lock()
		f.bodies = append(f.bodies, raw)
		f.mu.Unlock()
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && timeline && resp.StatusCode < http.StatusBadRequest && f.fail.CompareAndSwap(true, false) {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"unavailable","detail":"Synthetic transient timeline outage"}`)), Request: r}, nil
	}
	return resp, err
}

// Return an unchanged booking request so both channels exercise actual retries.
func fixPass3Booking(t *testing.T, k *kit, channel string) (string, func() coretest.Resp) {
	t.Helper()
	pick := k.slots(false)[0]
	if channel == "staff" {
		key := "fix-pass3-staff"
		body := k.phoneBody(phoneIn{date: pick.Date, clock: pick.Time, key: key, email: k.email(channel), phone: k.phone(), method: "pro_bono"})
		body["format"] = "video"
		return key, func() coretest.Resp { return k.do(coretest.Staff, "POST", "/api/phone-intake", "", body) }
	}
	p := k.public("SyntheticPass3/2026")
	p.start()
	lead := k.str(k.want(p.lead(k.email(channel), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	book := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": pick.Date, "time": pick.Time, "format": "video"}), http.StatusOK)
	p.tok = k.str(book, "step_token")
	body := map[string]any{"step_token": p.tok, "lead_id": lead, "amount_cents": feeCents}
	return lead, func() coretest.Resp { return p.do("POST", "/p/intake/api/public/pay", body) }
}

func TestFixPass3VideoWithoutContractsScope(t *testing.T) {
	k := newKit(t)
	k.Install(k.signed)
	k.want(k.decide("contracts:call"), http.StatusOK)
	k.firm()
	k.enablePublic()
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	refusal := k.ModuleClient("intake").Do("GET", "/api/v1/modules/contracts/meetings.provider.v1/providers", nil)
	if refusal.Code != http.StatusForbidden || k.code(refusal) != "scope_denied" {
		t.Fatalf("scope was not declined: %s", refusal.Body)
	}
	for _, channel := range []string{"staff", "public"} {
		t.Run(channel, func(t *testing.T) {
			key, book := fixPass3Booking(t, k, channel)
			result := k.want(book(), http.StatusCreated)
			if k.moduleCount(`SELECT count(*) FROM calendar_link_choices WHERE workflow_key=$1 AND direct=false`, key) != 1 {
				t.Fatal("declined scope did not choose phone")
			}
			event := k.moduleString(`SELECT calendar_event_id FROM bookings WHERE matter_id=$1`, k.str(result, "matter_id"))
			got := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil)
			video, _ := got.JSON["video"].(map[string]any)
			if video["requested"] != true || video["host_user_id"] != k.Attorney.ID || result.JSON["video_message"] != nil && result.JSON["video_message"] != "" {
				t.Fatalf("declined scope lost phone path: %s / %s", result.Body, got.Body)
			}
			k.want(book(), http.StatusOK)
		})
	}
}

func TestFixPass3TimelineRetryUsesFixedBody(t *testing.T) {
	for _, channel := range []string{"staff", "public"} {
		for _, owner := range []string{"phone", "direct"} {
			t.Run(channel+"/"+owner, func(t *testing.T) {
				k := newKit(t)
				transport := &fixPass3TimelineTransport{}
				k.coreHTTP = &http.Client{Transport: transport}
				k.Install(k.signed)
				k.ApproveAll("intake")
				k.firm()
				k.enablePublic()
				k.setSetting("booking_attorney_user_id", k.Attorney.ID)
				key, book := fixPass3Booking(t, k, channel)
				// Seed the durable owner choice to exercise both recovery paths without
				// starting an extra provider. A direct booking has no host configured yet.
				if _, err := k.ModuleDB("intake").Exec(`INSERT INTO calendar_link_choices(workflow_key,direct) VALUES ($1,$2)`, key, owner == "direct"); err != nil {
					t.Fatal(err)
				}
				before := k.matters()
				transport.fail.Store(true)
				k.want(book(), http.StatusBadGateway)
				if transport.fail.Load() {
					t.Fatal("timeline failure was not injected")
				}
				var event, matter string
				if err := k.ModuleDB("intake").QueryRow(`SELECT calendar_event_id,matter_id FROM bookings`).Scan(&event, &matter); err != nil {
					t.Fatal(err)
				}
				// The staff view computes the message live and only for intake's own link.
				if channel == "public" {
					view := k.want(k.do(coretest.Staff, "GET", "/api/leads/"+key, "", nil), http.StatusOK)
					message, _ := view.JSON["video_message"].(string)
					if (message != "") != (owner == "direct") {
						t.Fatalf("wrong live lead status: %s", view.Body)
					}
					page := k.want(k.do(coretest.Staff, "GET", "/lead?lead="+key, "", nil), http.StatusOK)
					if strings.Contains(page.Body, "video meeting link is not available") != (owner == "direct") {
						t.Fatalf("wrong live lead page: %s", page.Body)
					}
				}
				join := "https://meet.example.test/" + event
				k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+event, map[string]any{"location": join})
				result := k.want(book(), http.StatusCreated)
				k.want(book(), http.StatusOK)
				if k.matters() != before+1 || k.events() != 1 || k.moduleCount(`SELECT count(*) FROM bookings`) != 1 {
					t.Fatal("timeline retry duplicated booking or matter")
				}
				if k.Count(`SELECT count(*) FROM core.events WHERE matter_id=$1 AND summary LIKE '%video%'`, matter) != 0 {
					t.Fatal("live video status entered idempotent timeline")
				}
				action := "intake.call_taken"
				summary := "Intake call. Consult fee: Pro bono"
				if channel == "public" {
					action = "intake.lead_recorded"
					summary = "Public intake booked; consult fee due"
				}
				if k.Count(`SELECT count(*) FROM core.events WHERE matter_id=$1 AND action=$2 AND summary=$3`, matter, action, summary) != 1 {
					t.Fatal("timeline retry failed to record exactly one event")
				}
				var view coretest.Resp
				if channel == "staff" {
					view = k.want(k.do(coretest.Staff, "GET", "/api/phone-intake/"+k.str(result, "id"), "", nil), http.StatusOK)
				} else {
					view = k.want(k.do(coretest.Staff, "GET", "/api/leads/"+key, "", nil), http.StatusOK)
				}
				if view.JSON["video_join_url"] != join || view.JSON["video_message"] != nil && view.JSON["video_message"] != "" {
					t.Fatalf("live view did not refresh: %s", view.Body)
				}
				// Removing the live location changes only the staff display. The
				// saved timeline receipt remains independent of link availability.
				k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+event, map[string]any{"location": ""})
				viewPath, pagePath := "/api/leads/"+key, "/lead?lead="+key
				if channel == "staff" {
					viewPath, pagePath = "/api/phone-intake/"+k.str(result, "id"), "/phone-intake/"+k.str(result, "id")
				}
				view = k.want(k.do(coretest.Staff, "GET", viewPath, "", nil), http.StatusOK)
				message, _ := view.JSON["video_message"].(string)
				if (message != "") != (owner == "direct") {
					t.Fatalf("wrong live missing-link status: %s", view.Body)
				}
				page := k.want(k.do(coretest.Staff, "GET", pagePath, "", nil), http.StatusOK)
				if strings.Contains(page.Body, "video meeting link is not available") != (owner == "direct") {
					t.Fatalf("wrong live booking page: %s", page.Body)
				}
				transport.mu.Lock()
				defer transport.mu.Unlock()
				if len(transport.bodies) != 2 || !bytes.Equal(transport.bodies[0], transport.bodies[1]) {
					t.Fatalf("timeline body changed across retries: %q", transport.bodies)
				}
			})
		}
	}
}
