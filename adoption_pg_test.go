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

// Intake stops after core agreed to hand the video link request to the admin and before
// Intake moved its saved row. Core's request now belongs to the admin while Intake
// still names the staff member. Whoever tries next finishes the job: the admin repeats
// the hand-over, the staff member takes the request back, or the attorney takes it from
// the admin. The stand-in core moves a request only from the person who holds it.
func TestAdoptSavedRequestFinishesAfterIntakeStopsBeforeItsSave(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	people := map[string]string{"synthetic-staff-context": c.Staff.ID, "synthetic-admin-context": c.Admin.ID, "synthetic-attorney-context": c.Attorney.ID}
	type adoption struct {
		Original string         `json:"original_user_id"`
		Requests []savedRequest `json:"requests"`
	}
	coreHolder := map[string]string{}
	asked := 0
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, known := people[r.Header.Get(contextHeader)]
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/modules/" + ID + "/context-tokens/verify":
			writeJSON(w, http.StatusOK, map[string]string{"viewer_user_id": caller})
		case "POST " + adoptWorkflowPath:
			var in adoption
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !known || len(in.Requests) != 1 || in.Original == caller {
				http.Error(w, "unexpected synthetic hand-over", http.StatusBadRequest)
				return
			}
			asked++
			key := in.Requests[0].Key
			switch coreHolder[key] {
			case caller:
			case in.Original:
				coreHolder[key] = caller
			default:
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "message": "One of these requests belongs to another module or another person. Nothing was handed over."})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"adopted": 1})
		default:
			http.Error(w, "unexpected synthetic request", http.StatusBadRequest)
		}
	}))
	defer fake.Close()
	s.c.Core = fake.URL
	db := c.ModuleDB(ID)
	staff, admin := "user:"+c.Staff.ID, "user:"+c.Admin.ID
	for _, finisher := range []string{"admin", "staff", "attorney"} {
		t.Run(finisher, func(t *testing.T) {
			event := "synthetic-stopped-event-" + finisher
			request := savedRequest{Method: http.MethodPatch, Path: "/api/v1/calendar-events/" + event, Key: event + ":video-link"}
			if _, err := db.Exec(`INSERT INTO retry_requests(principal,method,path,idempotency_key,input_sha256,derived_json) VALUES ($1,$2,$3,$4,'synthetic-digest','{"location":"https://meet.example.test/synthetic"}')`, staff, request.Method, request.Path, request.Key); err != nil {
				t.Fatal(err)
			}
			coreHolder[request.Key] = c.Staff.ID
			rows := func(principal string) int {
				return c.Count(`SELECT count(*) FROM mod_intake.retry_requests WHERE principal=$1 AND method=$2 AND path=$3 AND idempotency_key=$4 AND input_sha256='synthetic-digest'`, principal, request.Method, request.Path, request.Key)
			}
			allRows := func() int {
				return c.Count(`SELECT count(*) FROM mod_intake.retry_requests WHERE method=$1 AND path=$2 AND idempotency_key=$3`, request.Method, request.Path, request.Key)
			}
			attempts := func() int {
				return c.Count(`SELECT count(*) FROM mod_intake.request_adoption_attempts WHERE method=$1 AND path=$2 AND idempotency_key=$3`, request.Method, request.Path, request.Key)
			}

			if _, err := db.Exec(`CREATE FUNCTION synthetic_request_stop() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic stop before the saved request moves'; END $$;
CREATE TRIGGER synthetic_request_stop BEFORE UPDATE ON retry_requests FOR EACH ROW EXECUTE FUNCTION synthetic_request_stop()`); err != nil {
				t.Fatal(err)
			}
			err := s.adoptSavedRequest(ctx, "synthetic-admin-context", request)
			if _, dropErr := db.Exec(`DROP TRIGGER synthetic_request_stop ON retry_requests; DROP FUNCTION synthetic_request_stop()`); dropErr != nil {
				t.Fatal(dropErr)
			}
			if err == nil || coreHolder[request.Key] != c.Admin.ID || rows(staff) != 1 || allRows() != 1 {
				t.Fatalf("the hand-over did not stop between core's answer and Intake's save: %v", err)
			}
			if c.Count(`SELECT count(*) FROM mod_intake.request_adoption_attempts WHERE method=$1 AND path=$2 AND idempotency_key=$3 AND from_principal=$4 AND to_principal=$5`, request.Method, request.Path, request.Key, staff, admin) != 1 || attempts() != 1 {
				t.Fatal("the stopped hand-over lost the attempt that lets the next try finish it")
			}

			token := "synthetic-" + finisher + "-context"
			me := people[token]
			if err := s.adoptSavedRequest(ctx, token, request); err != nil {
				t.Fatal(err)
			}
			if coreHolder[request.Key] != me || rows("user:"+me) != 1 || allRows() != 1 || attempts() != 0 {
				t.Fatalf("%s did not finish the stopped hand-over: core holder %s, %d saved rows, %d attempts", finisher, coreHolder[request.Key], allRows(), attempts())
			}
			// Finished: the same person's next try asks core for nothing.
			before := asked
			if err := s.adoptSavedRequest(ctx, token, request); err != nil || asked != before || rows("user:"+me) != 1 || attempts() != 0 {
				t.Fatalf("a finished hand-over was asked for again: %v", err)
			}
		})
	}
}
