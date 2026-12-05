package acceptance

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

type fixPass2Transport struct {
	path           string
	transportError bool
	fail           atomic.Bool
}

func (f *fixPass2Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic transport requires localhost")
	}
	if r.URL.Path == f.path && f.fail.CompareAndSwap(true, false) {
		if f.transportError {
			return nil, errors.New("synthetic transient broker failure")
		}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"unavailable","detail":"Synthetic transient outage"}`)), Request: r}, nil
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestFixPass2StaffVideoRetryBeforeEvent(t *testing.T) {
	for _, stage := range []string{"party", "payment", "broker_503", "broker_transport"} {
		t.Run(stage, func(t *testing.T) {
			k := newKit(t)
			transport := &fixPass2Transport{}
			k.coreHTTP = &http.Client{Transport: transport}
			k.Install(k.signed)
			k.ApproveAll("intake")
			k.firm()
			k.setFee()
			k.setSetting("booking_attorney_user_id", k.Attorney.ID)
			k.setSetting("meeting_host_provider_user_id", "synthetic-host")
			var mu sync.Mutex
			calls := map[string]int{}
			k.Serve("phone-zoom", func(m coretest.Module) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, raw, err := coretest.ReadDelivery(m, r)
					if err != nil {
						http.Error(w, err.Error(), http.StatusUnauthorized)
						return
					}
					var req struct {
						Input map[string]any `json:"input"`
					}
					if err := json.Unmarshal(raw, &req); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					event, _ := req.Input["calendar_event_id"].(string)
					mu.Lock()
					calls[event]++
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"join_url": "https://meet.example.test/" + event}})
				})
			})
			fixInstall(t, k, fixMeetingManifest)
			k.Admin.Must(http.StatusCreated, "POST", "/api/v1/modules/contract-links", map[string]string{"contract": "meetings.provider.v1", "consumer_id": "intake", "provider_id": "phone-zoom"})
			switch stage {
			case "party":
				transport.path = "/api/v1/matter-parties"
			case "payment":
				transport.path = "/api/v1/payments"
			default:
				transport.path = "/api/v1/modules/contracts/meetings.provider.v1/providers"
			}
			transport.transportError = stage == "broker_transport"
			transport.fail.Store(true)
			pick := k.slots(false)[0]
			key := "fix-pass2-" + stage
			body := k.phoneBody(phoneIn{date: pick.Date, clock: pick.Time, key: key, email: k.email(stage), phone: k.phone(), method: "cash"})
			body["format"] = "video"
			before := k.matters()
			k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusBadGateway)
			if k.moduleString(`SELECT matter_id FROM call_progress WHERE idempotency_key=$1`, key) == "" || k.events() != 0 || k.matters() != before+1 {
				t.Fatal("failure did not leave a saved matter before calendar creation")
			}
			if k.moduleCount(`SELECT count(*) FROM calendar_link_choices WHERE workflow_key=$1`, key) != 0 {
				t.Fatal("failed attempt permanently selected a link owner")
			}
			result := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusCreated)
			event := k.str(result, "calendar_event_id")
			want := "https://meet.example.test/" + event
			if result.JSON["video_join_url"] != want {
				t.Fatalf("retry lost join link: %s", result.Body)
			}
			got := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil)
			if got.JSON["video"] != nil || got.JSON["location"] != want {
				t.Fatalf("retry chose phone: %s", got.Body)
			}
			again := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusOK)
			if again.JSON["video_join_url"] != want || k.events() != 1 || k.matters() != before+1 {
				t.Fatalf("completion replay: %s", again.Body)
			}
			mu.Lock()
			defer mu.Unlock()
			if calls[event] != 1 || len(calls) != 1 {
				t.Fatalf("meeting calls: %v", calls)
			}
		})
	}
}

func TestFixPass3PhoneOwnedBookingHasNoMissingLinkNote(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	for _, channel := range []string{"staff", "public"} {
		t.Run(channel, func(t *testing.T) {
			pick := k.slots(false)[0]
			var result coretest.Resp
			if channel == "staff" {
				body := k.phoneBody(phoneIn{date: pick.Date, clock: pick.Time, key: "missing-phone-link", email: k.email(channel), phone: k.phone(), method: "pro_bono"})
				body["format"] = "video"
				result = k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusCreated)
				replay := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusOK)
				if replay.JSON["video_message"] != "" && replay.JSON["video_message"] != nil {
					t.Fatalf("replay falsely reported missing video: %s", replay.Body)
				}
				page := k.want(k.do(coretest.Staff, "GET", "/phone-intake/"+k.str(result, "id"), "", nil), http.StatusOK)
				if strings.Contains(page.Body, "video meeting link is not available") {
					t.Fatalf("staff page falsely reported missing link: %s", page.Body)
				}
			} else {
				p := k.public("SyntheticMissingVideo/2026")
				p.start()
				lead := k.str(k.want(p.lead(k.email(channel), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
				book := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": pick.Date, "time": pick.Time, "format": "video"}), http.StatusOK)
				p.tok = k.str(book, "step_token")
				result = k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "lead_id": lead, "amount_cents": feeCents}), http.StatusCreated)
			}
			if result.JSON["video_message"] != "" && result.JSON["video_message"] != nil {
				t.Fatalf("booking falsely reported missing video: %s", result.Body)
			}
			if k.Count(`SELECT count(*) FROM core.events WHERE matter_id=$1 AND summary LIKE '%video meeting link is not available%'`, k.str(result, "matter_id")) != 0 {
				t.Fatal("live missing video message was written to staff timeline")
			}
		})
	}
}
