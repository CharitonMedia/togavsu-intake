package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The video link update is keyed by its calendar event. When the staff member who
// started an intake already sent it, the person finishing the intake asks core to hand
// that one request over before sending it again, and the saved row moves with it.
func TestAdoptSavedRequestMovesTheEventKeyedVideoLink(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	staff, admin := "user:"+c.Staff.ID, "user:"+c.Admin.ID
	request := savedRequest{Method: http.MethodPatch, Path: "/api/v1/calendar-events/synthetic-event", Key: "synthetic-event:video-link"}
	if _, err := s.c.DB.Exec(`INSERT INTO retry_requests(principal,method,path,idempotency_key,input_sha256,derived_json) VALUES ($1,$2,$3,$4,'synthetic-digest','{"location":"https://meet.example.test/synthetic"}')`, staff, request.Method, request.Path, request.Key); err != nil {
		t.Fatal(err)
	}
	type adoption struct {
		Original string         `json:"original_user_id"`
		Requests []savedRequest `json:"requests"`
	}
	var asked []adoption
	status := http.StatusForbidden
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/modules/" + ID + "/context-tokens/verify":
			writeJSON(w, http.StatusOK, map[string]string{"viewer_user_id": c.Admin.ID})
		case "POST " + adoptWorkflowPath:
			var in adoption
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.Header.Get(contextHeader) != "synthetic-admin-context" {
				http.Error(w, "unexpected synthetic hand-over", http.StatusBadRequest)
				return
			}
			asked = append(asked, in)
			if status != http.StatusOK {
				writeJSON(w, status, map[string]string{"code": "forbidden", "message": "One of these requests belongs to another module or another person. Nothing was handed over."})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"adopted": 1})
		default:
			http.Error(w, "unexpected synthetic request", http.StatusBadRequest)
		}
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	holders := func(principal string) int {
		return c.Count(`SELECT count(*) FROM mod_intake.retry_requests WHERE principal=$1 AND method=$2 AND path=$3 AND idempotency_key=$4 AND input_sha256='synthetic-digest'`, principal, request.Method, request.Path, request.Key)
	}

	// Core refuses: the row stays with the staff member, and staff are told what to do.
	err := s.adoptSavedRequest(ctx, "synthetic-admin-context", request)
	if !isInputCode(err, "workflow_adoption_refused") || holders(staff) != 1 || holders(admin) != 0 {
		t.Fatalf("a refused hand-over moved the saved request: %v", err)
	}
	// Core agrees: the row moves to the admin.
	status = http.StatusOK
	if err := s.adoptSavedRequest(ctx, "synthetic-admin-context", request); err != nil {
		t.Fatal(err)
	}
	if holders(staff) != 0 || holders(admin) != 1 {
		t.Fatal("the saved request did not move to the person finishing the intake")
	}
	if len(asked) != 2 || asked[1].Original != c.Staff.ID || len(asked[1].Requests) != 1 || asked[1].Requests[0] != request {
		t.Fatalf("core was asked for the wrong hand-over: %+v", asked)
	}
	// The admin's own row needs no hand-over, and a module with no person asks for none.
	if err := s.adoptSavedRequest(ctx, "synthetic-admin-context", request); err != nil || len(asked) != 2 {
		t.Fatalf("a request the person already holds was handed over again: %v", err)
	}
	if err := s.adoptSavedRequest(ctx, "", request); err != nil || len(asked) != 2 || holders(admin) != 1 {
		t.Fatalf("a module with no person asked for a hand-over: %v", err)
	}
}
