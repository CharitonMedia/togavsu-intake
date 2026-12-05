package intake

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFixPass8AdoptionCompareAndSwap(t *testing.T) {
	s, c := reviewServer(t)
	ctx := context.Background()
	for _, change := range []string{"principal", "digest", "deleted"} {
		t.Run(change, func(t *testing.T) {
			key := newID()
			legacy := phoneRequest{IdempotencyKey: key, First: "Avery", Last: "Sample", Email: "avery@example.test", ContactID: "synthetic-contact", Date: "2026-12-01", Time: "09:00"}
			owner := "user:" + c.Staff.ID
			saved, _ := inputDigest(legacy)
			if err := s.bindWorkflow(ctx, key, owner, legacy); err != nil {
				t.Fatal(err)
			}
			if _, err := s.c.DB.Exec(`INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,result_json,created_at,updated_at) VALUES ($1,$2,'synthetic','synthetic',15000,'{"status":"approved"}',$3,$3)`, key, newID(), s.now()); err != nil {
				t.Fatal(err)
			}
			// The visibility read happens after adoption reads its owner/digest,
			// and before the transaction that must compare both saved values.
			mutation := make(chan error, 1)
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/contacts/synthetic-contact" {
					http.Error(w, "unexpected synthetic request", http.StatusBadRequest)
					return
				}
				var err error
				switch change {
				case "principal":
					_, err = s.c.DB.Exec(`UPDATE retry_workflows SET principal='user:synthetic-other' WHERE workflow_key=$1`, key)
				case "digest":
					_, err = s.c.DB.Exec(`UPDATE retry_workflows SET input_sha256='synthetic-changed' WHERE workflow_key=$1`, key)
				case "deleted":
					_, err = s.c.DB.Exec(`DELETE FROM retry_workflows WHERE workflow_key=$1`, key)
				}
				mutation <- err
				writeJSON(w, http.StatusOK, map[string]string{"id": "synthetic-contact"})
			}))
			defer fake.Close()
			s.c.Core = fake.URL
			err := s.staffWorkflow(ctx, viewer{UserID: c.Admin.ID, Roles: []string{"admin"}}, key, workflowInput(legacy), legacy)
			if !isInputCode(err, "idempotency_conflict") {
				t.Fatalf("stale adoption succeeded: %v", err)
			}
			if err := <-mutation; err != nil {
				t.Fatal(err)
			}
			if c.Count(`SELECT count(*) FROM mod_intake.workflow_adoptions WHERE workflow_key=$1`, key) != 0 {
				t.Fatal("failed adoption committed an audit")
			}
			if change == "deleted" {
				if c.Count(`SELECT count(*) FROM mod_intake.retry_workflows WHERE workflow_key=$1`, key) != 0 {
					t.Fatal("adoption recreated deleted workflow")
				}
				return
			}
			if change == "principal" {
				owner = "user:synthetic-other"
			} else {
				saved = "synthetic-changed"
			}
			if c.Count(`SELECT count(*) FROM mod_intake.retry_workflows WHERE workflow_key=$1 AND principal=$2 AND input_sha256=$3`, key, owner, saved) != 1 {
				t.Fatal("stale adoption overwrote concurrent workflow change")
			}
		})
	}
}
