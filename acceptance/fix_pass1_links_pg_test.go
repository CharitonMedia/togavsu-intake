package acceptance

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

const fixMeetingManifest = `id: phone-zoom
name: Synthetic Meetings
version: "1.0.0"
author: Chariton Media
license: Same as Togavsu
container:
  image: ghcr.io/example/phone-zoom
  digest: sha256:5555555555555555555555555555555555555555555555555555555555555555
  port: 8080
permissions:
  - scope: contracts:provide
    reason: Return synthetic meeting links.
provides:
  - contract: meetings.provider.v1
    operations:
      - name: create_meeting_link
        path: /create
`

const fixPhoneManifest = `id: phone
name: Synthetic Calendar Phone
version: "1.0.0"
author: Chariton Media
license: Same as Togavsu
container:
  image: ghcr.io/example/phone
  digest: sha256:5555555555555555555555555555555555555555555555555555555555555555
  port: 8080
  events: /events
permissions:
  - scope: contracts:call
    reason: Create synthetic meeting links for requested calendar videos.
  - scope: calendar:read
    reason: Read requested videos.
  - scope: calendar:write
    reason: Store synthetic meeting links.
  - scope: events:read
    reason: Hear calendar changes.
consumes:
  - contract: meetings.provider.v1
events:
  - calendar_event.created
  - calendar_event.updated
`

func fixInstall(t *testing.T, k *kit, manifest string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{modulekit.ManifestFile: []byte(manifest), "migrations/0001_fixture.sql": []byte("CREATE TABLE fixture (id TEXT PRIMARY KEY);\n")}
	signed, _, err := modulekit.BuildInstallable(priv, files)
	if err != nil {
		t.Fatal(err)
	}
	k.TrustKey("Synthetic meeting test", pub)
	k.Install(signed)
	id := strings.TrimPrefix(strings.SplitN(manifest, "\n", 2)[0], "id: ")
	k.ApproveAll(id)
}

func TestFixPass1VideoLinkOwnership(t *testing.T) {
	for _, channel := range []string{"staff", "public"} {
		for _, mode := range []string{"direct_without_phone", "phone", "direct_with_phone"} {
			t.Run(channel+"/"+mode, func(t *testing.T) {
				k := newKit(t)
				transport := &reviewFixTransport{}
				k.coreHTTP = &http.Client{Transport: transport}
				k.Install(k.signed)
				k.ApproveAll("intake")
				k.firm()
				k.enablePublic()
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
							RequestID string         `json:"request_id"`
							Input     map[string]any `json:"input"`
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
						_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"join_url": "https://meet.example.test/" + event, "provider_meeting_id": "synthetic-meeting"}})
					})
				})
				fixInstall(t, k, fixMeetingManifest)
				if mode != "direct_without_phone" {
					k.Serve("phone", func(m coretest.Module) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							_, raw, err := coretest.ReadDelivery(m, r)
							if err != nil {
								http.Error(w, err.Error(), http.StatusUnauthorized)
								return
							}
							var ev struct {
								RecordID string `json:"record_id"`
							}
							if err := json.Unmarshal(raw, &ev); err != nil {
								http.Error(w, err.Error(), http.StatusBadRequest)
								return
							}
							bot := k.ModuleClient("phone")
							got := bot.Do("GET", "/api/v1/calendar-events/"+ev.RecordID, nil)
							if got.Code != http.StatusOK {
								http.Error(w, got.Body, http.StatusBadGateway)
								return
							}
							video, _ := got.JSON["video"].(map[string]any)
							if video["requested"] == true && got.JSON["location"] == "" {
								link := bot.Do("POST", "/api/v1/modules/contracts/meetings.provider.v1/create_meeting_link", map[string]any{"request_id": ev.RecordID, "input": map[string]any{"calendar_event_id": ev.RecordID, "topic": "Consult", "start": got.JSON["starts_at"], "duration_minutes": 30, "host_provider_user_id": "synthetic-host"}})
								if link.Code != http.StatusOK || link.JSON["ok"] != true {
									http.Error(w, link.Body, http.StatusBadGateway)
									return
								}
								result := link.JSON["result"].(map[string]any)
								patch := bot.Do("PATCH", "/api/v1/calendar-events/"+ev.RecordID, map[string]any{"location": result["join_url"], "video": map[string]any{"provider": "phone-zoom", "provider_meeting_id": result["provider_meeting_id"]}})
								if patch.Code != http.StatusOK {
									http.Error(w, patch.Body, http.StatusBadGateway)
									return
								}
							}
							w.WriteHeader(http.StatusNoContent)
						})
					})
					fixInstall(t, k, fixPhoneManifest)
					k.Admin.Must(http.StatusCreated, "POST", "/api/v1/modules/contract-links", map[string]string{"contract": "meetings.provider.v1", "consumer_id": "phone", "provider_id": "phone-zoom"})
				}
				if mode != "phone" {
					k.Admin.Must(http.StatusCreated, "POST", "/api/v1/modules/contract-links", map[string]string{"contract": "meetings.provider.v1", "consumer_id": "intake", "provider_id": "phone-zoom"})
				}
				// The published admin module reads cannot detect phone for a module bearer.
				for _, path := range []string{"/api/v1/modules", "/api/v1/modules/phone"} {
					k.ModuleClient("intake").Must(http.StatusForbidden, "GET", path, nil)
				}
				pick := k.slots(false)[0]
				var event string
				var retry func()
				if channel == "staff" {
					body := k.phoneBody(phoneIn{date: pick.Date, clock: pick.Time, key: "link-ownership", email: k.email("link"), phone: k.phone(), method: "pro_bono"})
					body["format"] = "video"
					if mode == "direct_with_phone" {
						transport.loseEvent.Store(true)
						k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusBadGateway)
					}
					result := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusCreated)
					event = k.str(result, "calendar_event_id")
					retry = func() { k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body), http.StatusOK) }
				} else {
					p := k.public("SyntheticLinks/2026")
					p.start()
					lead := k.str(k.want(p.lead(k.email("link"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
					book := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": pick.Date, "time": pick.Time, "format": "video"}), http.StatusOK)
					p.tok = k.str(book, "step_token")
					pay := map[string]any{"step_token": p.tok, "lead_id": lead, "amount_cents": feeCents}
					if mode == "direct_with_phone" {
						transport.loseEvent.Store(true)
						k.want(p.do("POST", "/p/intake/api/public/pay", pay), http.StatusBadGateway)
					}
					k.want(p.do("POST", "/p/intake/api/public/pay", pay), http.StatusCreated)
					event = k.moduleString(`SELECT calendar_event_id FROM bookings WHERE lead_id=$1`, lead)
					retry = func() { k.want(p.do("POST", "/p/intake/api/public/pay", pay), http.StatusOK) }
				}
				k.DeliverEvents()
				retry()
				k.DeliverEvents()
				got := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+event, nil)
				if got.JSON["location"] != "https://meet.example.test/"+event {
					t.Fatalf("missing join link: %s", got.Body)
				}
				if mode == "phone" {
					if got.JSON["video"].(map[string]any)["provider"] != "phone-zoom" {
						t.Fatalf("phone did not own video: %s", got.Body)
					}
				} else if got.JSON["video"] != nil {
					t.Fatalf("direct booking also requested phone automation: %s", got.Body)
				}
				mu.Lock()
				defer mu.Unlock()
				if calls[event] != 1 || len(calls) != 1 {
					t.Fatalf("meeting requests: %v", calls)
				}
			})
		}
	}
}
