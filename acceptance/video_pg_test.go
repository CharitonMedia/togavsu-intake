package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

type videoCapture struct {
	mu      sync.Mutex
	creates []map[string]any
}

func (v *videoCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	if host := r.URL.Hostname(); host != "localhost" && host != "127.0.0.1" {
		return nil, errors.New("synthetic video transport requires localhost")
	}
	if r.Method == "POST" && r.URL.Path == "/api/v1/calendar-events" {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var body map[string]any
		if err = json.Unmarshal(raw, &body); err != nil {
			return nil, err
		}
		v.mu.Lock()
		v.creates = append(v.creates, body)
		v.mu.Unlock()
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestIntake2IVideoBookings(t *testing.T) {
	for _, channel := range []string{"phone", "public"} {
		for _, choice := range []string{"video", "video_day", "in_person", "telephone"} {
			t.Run(channel+"/"+choice, func(t *testing.T) {
				k := newKit(t)
				capture := &videoCapture{}
				k.coreHTTP = &http.Client{Transport: capture}
				k.Install(k.signed)
				k.ApproveAll("intake")
				k.firm()
				k.enablePublic()
				k.setSetting("booking_attorney_user_id", k.Attorney.ID)
				pick := k.slots(false)[0]
				format := choice
				if choice == "video_day" {
					format = "" // An omitted format must resolve to the offered video slot.
					day := mustTime(pick.Start).In(chicago())
					day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, chicago())
					k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Video only", "kind": "other", "all_day": true, "starts_at": day.Format(time.RFC3339), "ends_at": day.AddDate(0, 0, 1).Format(time.RFC3339)})
				}
				var event string
				if channel == "phone" {
					body := k.phoneBody(phoneIn{date: pick.Date, clock: pick.Time, key: "video-synthetic", email: k.email("video"), phone: k.phone(), method: "pro_bono"})
					body["format"] = format
					// Explicit attorney works even when no firm default is configured.
					if choice == "video" {
						k.setSetting("booking_attorney_user_id", "")
						body["attorney_user_id"] = k.Attorney.ID
					}
					result := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusCreated)
					event = k.str(result, "calendar_event_id")
				} else {
					p := k.public("SyntheticVideo/2026")
					p.start()
					lead := k.str(k.want(p.lead(k.email("video"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
					body := map[string]any{"step_token": p.tok, "lead_id": lead, "date": pick.Date, "time": pick.Time, "format": format}
					if choice == "video" {
						k.setSetting("booking_attorney_user_id", "")
						body["attorney_user_id"] = k.Attorney.ID
					}
					book := k.want(p.do("POST", "/p/intake/api/public/book", body), http.StatusOK)
					p.tok = k.str(book, "step_token")
					k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "lead_id": lead, "amount_cents": feeCents}), http.StatusCreated)
					event = k.moduleString(`SELECT calendar_event_id FROM bookings WHERE lead_id=$1`, lead)
				}
				got := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil)
				capture.mu.Lock()
				defer capture.mu.Unlock()
				if len(capture.creates) != 1 {
					t.Fatalf("create count: %d", len(capture.creates))
				}
				sent := capture.creates[0]
				if choice == "video" || choice == "video_day" {
					want := map[string]any{"requested": true, "provider": nil, "host_user_id": k.Attorney.ID, "provider_meeting_id": nil}
					if !reflect.DeepEqual(sent["video"], want) || !reflect.DeepEqual(got.JSON["video"], want) {
						t.Fatalf("video sent=%v stored=%v", sent, got.JSON)
					}
				} else if _, present := sent["video"]; present || got.JSON["video"] != nil {
					t.Fatalf("non-video booking sent video: %v", sent)
				}
			})
		}
	}
}

func TestIntake2IVideoRequiresActiveAttorney(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	pick := k.slots(false)[0]
	before := k.matters()
	for _, id := range []string{"", k.Staff.ID} {
		body := k.phoneBody(phoneIn{date: pick.Date, clock: pick.Time, key: "invalid-video-" + id, email: k.email("invalid-video"), phone: k.phone(), method: "pro_bono"})
		body["format"], body["attorney_user_id"] = "video", id
		k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusUnprocessableEntity)
	}
	if k.matters() != before || k.events() != 0 {
		t.Fatal("invalid video host wrote matter or event")
	}
}

func TestIntake2IVideoRecoveryAndRebooking(t *testing.T) {
	k, p, lead, _, ctl, transport := reviewFixCard(t)
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	pick := k.slots(false)[0]
	day := mustTime(pick.Start).In(chicago())
	day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, chicago())
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Video only", "kind": "other", "all_day": true, "starts_at": day.Format(time.RFC3339), "ends_at": day.AddDate(0, 0, 1).Format(time.RFC3339)})
	before := k.events()

	book := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": pick.Date, "time": pick.Time, "format": "video"}), http.StatusOK)
	p.tok = k.str(book, "step_token")
	transport.loseEvent.Store(true)
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, fakeCardToken(t))), http.StatusConflict)
	if k.events() != before+1 {
		t.Fatal("response loss did not leave one event")
	}
	snapshot := k.moduleString(`SELECT create_json FROM lead_calendar_requests WHERE lead_id=$1`, lead)
	if !bytes.Contains([]byte(snapshot), []byte(`"video"`)) {
		t.Fatal("create snapshot lost video")
	}
	// Rebook the same video-day slot with format omitted while its original
	// event id is still unknown. Recovery must retain video intent and host.
	book = k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": pick.Date, "time": pick.Time}), http.StatusOK)
	p.tok = k.str(book, "step_token")

	event := k.moduleString(`SELECT calendar_event_id FROM lead_calendar_events WHERE lead_id=$1`, lead)
	provider, meeting, join := "phone-zoom", "synthetic-meeting", "https://meet.example.test/sample"
	// Phone writes only the fields it owns; core preserves the booking's
	// requested flag and host while merging the provider assignment.
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+event, map[string]any{"video": map[string]any{"provider": provider, "provider_meeting_id": meeting}, "location": join})
	// Move that recovered event to another slot, again leaving format omitted.
	pick = k.slots(false)[0]
	book = k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": pick.Date, "time": pick.Time}), http.StatusOK)
	p.tok = k.str(book, "step_token")
	k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, "")), http.StatusCreated)
	got := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil)
	want := map[string]any{"requested": true, "provider": provider, "host_user_id": k.Attorney.ID, "provider_meeting_id": meeting}
	if k.events() != before+1 || ctl.processor.Charges() != 1 || got.JSON["location"] != join || !reflect.DeepEqual(got.JSON["video"], want) || !mustTime(k.str(got, "starts_at")).Equal(mustTime(pick.Start)) {
		t.Fatalf("video recovery/rebook: %s", got.Body)
	}
}

func TestIntake2IStaffVideoDefaultSurvivesRetry(t *testing.T) {
	k := newKit(t)
	transport := &reviewFixTransport{}
	k.coreHTTP = &http.Client{Transport: transport}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.setFee()
	k.setSetting("booking_attorney_user_id", k.Attorney.ID)
	pick := k.slots(false)[0]
	body := k.phoneBody(phoneIn{key: "stable-video-default", date: pick.Date, clock: pick.Time, email: k.email("stable-video"), phone: k.phone(), method: "pro_bono"})
	body["format"] = "video"
	transport.loseEvent.Store(true)
	k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusBadGateway)
	if k.events() != 1 {
		t.Fatal("lost response did not create one event")
	}
	k.setSetting("booking_attorney_user_id", "")
	result := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusCreated)
	event := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+k.str(result, "calendar_event_id"), nil)
	if k.events() != 1 || event.JSON["video"].(map[string]any)["host_user_id"] != k.Attorney.ID {
		t.Fatal("changed default broke stable video retry")
	}
}
