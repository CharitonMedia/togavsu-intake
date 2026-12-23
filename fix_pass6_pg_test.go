package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestFixPass6DigestScope(t *testing.T) {
	in := phoneRequest{IdempotencyKey: "synthetic", First: "Avery", Last: "Sample", Email: "avery@example.test", Phone: "+15555550123", PracticeAreaID: "synthetic-area", Referral: "Synthetic source", Situation: "Synthetic matter", Notes: "Original note", ContactID: "synthetic-contact", AttachMatterID: "synthetic-matter", Method: "card", AmountCents: 15000, Others: []string{"Riley Placeholder"}}
	booking := map[string]bool{"Date": true, "Time": true, "StartsAt": true, "Format": true, "AttorneyUserID": true, "Emergency": true, "PaymentToken": true, "AmountSet": true}
	for i := 0; i < reflect.TypeOf(in).NumField(); i++ {
		name := reflect.TypeOf(in).Field(i).Name
		t.Run(name, func(t *testing.T) {
			changed := in
			field := reflect.ValueOf(&changed).Elem().FieldByName(name)
			switch field.Kind() {
			case reflect.String:
				field.SetString("changed")
			case reflect.Bool:
				field.SetBool(!field.Bool())
			case reflect.Int:
				field.SetInt(field.Int() + 1)
			case reflect.Slice:
				field.Set(reflect.ValueOf([]string{"Changed synthetic person"}))
			}
			a, _ := inputDigest(workflowInput(in))
			b, _ := inputDigest(workflowInput(changed))
			out := booking[name] || name == "AmountCents"
			if (a == b) != out {
				t.Fatalf("workflow field %s: equal=%v want=%v", name, a == b, out)
			}
			a, _ = cardDigest(in)
			b, _ = cardDigest(changed)
			if (a == b) != booking[name] {
				t.Fatalf("card field %s: equal=%v want=%v", name, a == b, booking[name])
			}
		})
	}
}

func TestFixPass6OpeningZoneFailure(t *testing.T) {
	s, c := reviewServer(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	s.c.Now = func() time.Time { return time.Date(2026, 11, 25, 2, 0, 0, 0, time.UTC) }
	fault := &pass4LostWrite{}
	fault.failZone.Store(true)
	s.c.HTTP = &http.Client{Transport: fault}
	key := newID()
	if date, err := s.openingDate(context.Background(), "", key); err == nil || date != "" {
		t.Fatalf("zone outage fixed a date: %s %v", date, err)
	}
	if c.Count(`SELECT count(*) FROM mod_intake.continuation_openings WHERE workflow_key=$1`, key) != 0 {
		t.Fatal("saved fallback date")
	}
	fault.failZone.Store(false)
	date, err := New(s.c).openingDate(context.Background(), "", key)
	if err != nil || date != "2026-11-24" {
		t.Fatalf("retry: %s %v", date, err)
	}
	fault.failZone.Store(true)
	date, err = New(s.c).openingDate(context.Background(), "", key)
	if err != nil || date != "2026-11-24" {
		t.Fatalf("saved date needed zone lookup: %s %v", date, err)
	}
}

func TestFixPass6PublicLegacyEmergency(t *testing.T) {
	s, _ := reviewServer(t)
	key := "public:" + newID()
	identity := phoneRequest{First: "Avery", Last: "Sample", Email: "avery@example.test", Phone: "+15555550123", PracticeAreaID: "synthetic", Emergency: true}
	if err := s.bindWorkflow(context.Background(), key, "module:"+ID, identity); err != nil {
		t.Fatal(err)
	}
	legacy := identity
	identity.Emergency = false
	if err := s.bindWorkflow(context.Background(), key, "module:"+ID, identity, legacy); err != nil {
		t.Fatal(err)
	}
	identity.Email = "changed@example.test"
	if err := s.bindWorkflow(context.Background(), key, "module:"+ID, identity, legacyCardIdentity(identity)); !isInputCode(err, "idempotency_conflict") {
		t.Fatalf("changed identity: %v", err)
	}
}
func legacyCardIdentity(in phoneRequest) phoneRequest { in.Emergency = true; return in }

func TestFixPass7AdminLegacyAdoption(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	admin := viewer{UserID: c.Admin.ID, Roles: []string{"admin"}}
	for _, changed := range []string{"exact", "email", "booking"} {
		t.Run(changed, func(t *testing.T) {
			key := newID()
			legacy := phoneRequest{IdempotencyKey: key, First: "Avery", Last: "Sample", Email: "avery@example.test", Phone: "+15555550123", PracticeAreaID: c.PracticeArea, Method: "card", Date: "2026-12-01", Time: "09:00", Format: "in_person"}
			if err := s.bindWorkflow(ctx, key, "user:"+c.Staff.ID, legacy); err != nil {
				t.Fatal(err)
			}
			if _, err := s.c.DB.Exec(`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,result_json,created_at,updated_at) VALUES ($1,$2,'synthetic','synthetic',15000,'{"status":"approved"}',$3,$3)`, key, newID(), s.now()); err != nil {
				t.Fatal(err)
			}
			attempt := legacy
			switch changed {
			case "email":
				attempt.Email = "changed@example.test"
			case "booking":
				attempt.Time = "10:00"
			}
			err := s.staffWorkflow(ctx, admin, key, workflowInput(attempt), attempt)
			if changed != "exact" {
				if !isInputCode(err, "idempotency_conflict") {
					t.Fatalf("changed legacy input adopted: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var owner, digest string
			if err := s.c.DB.QueryRow(`SELECT principal,input_sha256 FROM retry_workflows WHERE workflow_key=$1`, key).Scan(&owner, &digest); err != nil {
				t.Fatal(err)
			}
			var audits int
			if err := s.c.DB.QueryRow(`SELECT count(*) FROM workflow_adoptions WHERE workflow_key=$1 AND from_principal=$2 AND to_principal=$3`, key, "user:"+c.Staff.ID, "user:"+c.Admin.ID).Scan(&audits); err != nil {
				t.Fatal(err)
			}
			if changed != "exact" {
				oldDigest, _ := inputDigest(legacy)
				if owner != "user:"+c.Staff.ID || digest != oldDigest || audits != 0 {
					t.Fatal("refused adoption changed ownership, digest or audit")
				}
				return
			}
			newDigest, _ := inputDigest(workflowInput(legacy))
			if owner != "user:"+c.Admin.ID || digest != newDigest || audits != 1 {
				t.Fatal("exact legacy adoption did not upgrade the digest with audited ownership")
			}
			attempt.Time = "10:00"
			if err := s.staffWorkflow(ctx, admin, key, workflowInput(attempt), attempt); err != nil {
				t.Fatalf("adopted workflow did not use the new digest: %v", err)
			}
		})
	}
}

func TestFixPass6LegacyLookupIndex(t *testing.T) {
	s, _ := reviewServer(t)
	tx, err := s.c.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`SET LOCAL enable_seqscan=off`); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"public:" + newID(), newID()} {
		var raw []byte
		if err = tx.QueryRow(`EXPLAIN (ANALYZE, FORMAT JSON) `+legacyContinuationSQL, key).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans any
		if err = json.Unmarshal(raw, &plans); err != nil {
			t.Fatal(err)
		}
		walkPlan(t, plans, strings.HasPrefix(key, "public:"))
	}
}
func walkPlan(t *testing.T, v any, public bool) {
	t.Helper()
	switch n := v.(type) {
	case []any:
		for _, child := range n {
			walkPlan(t, child, public)
		}
	case map[string]any:
		if n["Relation Name"] == "leads" {
			if n["Node Type"] == "Seq Scan" || !strings.Contains(n["Index Cond"].(string), "id =") {
				t.Fatalf("lead primary key unused: %v", n)
			}
			if !public && n["Actual Loops"].(float64) != 0 {
				t.Fatalf("staff key read leads: %v", n)
			}
		}
		for _, child := range n {
			walkPlan(t, child, public)
		}
	}
}

// Any attorney, staff member or admin can pick up a coworker's approved phone intake by
// retrying it with the original details. A client context cannot.
func TestFirmPersonAdoptsApprovedWorkflow(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		v      viewer
		adopts bool
	}{
		{"attorney", viewer{UserID: c.Attorney.ID, Roles: []string{"attorney"}}, true},
		{"admin", viewer{UserID: c.Admin.ID, Roles: []string{"admin"}}, true},
		{"client", viewer{UserID: c.Client.ID, Roles: []string{"client"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := newID()
			in := phoneRequest{IdempotencyKey: key, First: "Avery", Last: "Sample", Email: "avery@example.test", Phone: "+15555550123", PracticeAreaID: c.PracticeArea, Method: "card", Date: "2026-12-01", Time: "09:00", Format: "in_person"}
			if err := s.bindWorkflow(ctx, key, "user:"+c.Staff.ID, workflowInput(in)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.c.DB.Exec(`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,result_json,created_at,updated_at) VALUES ($1,$2,'synthetic','synthetic',15000,'{"status":"approved"}',$3,$3)`, key, newID(), s.now()); err != nil {
				t.Fatal(err)
			}
			err := s.staffWorkflow(ctx, tc.v, key, workflowInput(in))
			var owner string
			if qerr := s.c.DB.QueryRow(`SELECT principal FROM retry_workflows WHERE workflow_key=$1`, key).Scan(&owner); qerr != nil {
				t.Fatal(qerr)
			}
			if tc.adopts {
				if err != nil || owner != "user:"+tc.v.UserID {
					t.Fatalf("adoption: owner %s, %v", owner, err)
				}
				return
			}
			if !isInputCode(err, "idempotency_conflict") || owner != "user:"+c.Staff.ID {
				t.Fatalf("client adopted: owner %s, %v", owner, err)
			}
		})
	}
}
