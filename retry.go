package intake

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

func inputDigest(body any) (string, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func retryConflict() error {
	return conflictErr("idempotency_conflict", "This intake key belongs to different caller details or another staff member. Restore the original details to finish this intake; use a new key for a separate intake.", nil)
}

// Booking choices are adjustable until their separately keyed calendar write.
// Keep the identity of the person, matter and record content bound throughout.
func workflowInput(in phoneRequest) phoneRequest {
	in.PaymentToken = ""
	in.AmountCents, in.AmountSet = zero, false
	return withoutBooking(in)
}

func withoutBooking(in phoneRequest) phoneRequest {
	in.Date, in.Time, in.StartsAt = "", "", ""
	in.Format, in.AttorneyUserID, in.Emergency = "", "", false
	return in
}

// The live call claim serializes adoption with every continuation. A retry by
// another attorney, staff member or admin may adopt an approved workflow only with
// exactly the original identity.
// The audit and owner change commit together. Cross-viewer replay of partial
// core writes is held back until the core supports transferring their identity.
func (s *Server) staffWorkflow(ctx context.Context, v viewer, key string, input phoneRequest, legacy ...any) error {
	err := s.checkWorkflow(ctx, key, "user:"+v.UserID, input, legacy...)
	if err != nil {
		if !isInputCode(err, "idempotency_conflict") || !v.firm() {
			return err
		}
		approved, lookupErr := s.cardApproved(ctx, key)
		if lookupErr != nil {
			return lookupErr
		}
		if !approved {
			return err
		}
		digest, digestErr := inputDigest(input)
		if digestErr != nil {
			return digestErr
		}
		var owner, saved string
		if lookupErr := s.c.DB.QueryRowContext(ctx, `SELECT principal,input_sha256 FROM retry_workflows WHERE workflow_key=$1`, key).Scan(&owner, &saved); lookupErr != nil {
			return lookupErr
		}
		if saved != digest {
			matched := false
			for _, old := range legacy {
				oldDigest, digestErr := inputDigest(old)
				if digestErr != nil {
					return digestErr
				}
				if saved == oldDigest {
					matched = true
					break
				}
			}
			if !matched {
				return err
			}
		}
		// Core binds write replay to the original delegated viewer, even when
		// the module sends an identical body. Without a core adoption/recovery
		// operation we must not strand the original owner by transferring a
		// partially written workflow. Completed local results need no writes.
		var complete, sent bool
		if lookupErr := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM intake_calls WHERE idempotency_key=$1 AND payment_decline_json=''), EXISTS(SELECT 1 FROM retry_requests WHERE principal=$2 AND idempotency_key=ANY(ARRAY[$1 || ':contact',$1 || ':phone',$1 || ':email',$1 || ':matter',$1 || ':party',$1 || ':event',$1 || ':note',$1 || ':timeline',$1 || ':portal',$1 || ':pay',$1 || ':processor-recording']) UNION ALL SELECT 1 FROM fixed_requests WHERE idempotency_key=ANY(ARRAY[$1 || ':contact',$1 || ':phone',$1 || ':email',$1 || ':matter',$1 || ':party',$1 || ':event',$1 || ':note',$1 || ':timeline',$1 || ':portal',$1 || ':pay',$1 || ':processor-recording']))`, key, owner).Scan(&complete, &sent); lookupErr != nil {
			return lookupErr
		}
		if sent && !complete {
			return conflictErr("workflow_adoption_pending", "The card was approved. Ask the original staff member to retry this incomplete intake; core cannot transfer its existing record requests to another user. Do not pay again.", nil)
		}
		// Apply normal record visibility checks before changing ownership.
		var contact, matter sql.NullString
		if lookupErr := s.c.DB.QueryRowContext(ctx, `SELECT contact_id,matter_id FROM call_progress WHERE idempotency_key=$1`, key).Scan(&contact, &matter); lookupErr != nil && lookupErr != sql.ErrNoRows {
			return lookupErr
		}
		if existing, ok, lookupErr := s.callByKey(ctx, key); lookupErr != nil {
			return lookupErr
		} else if ok {
			contact, matter = sql.NullString{String: existing.ContactID, Valid: true}, existing.MatterID
		}
		if !contact.Valid && input.ContactID != "" {
			contact = sql.NullString{String: input.ContactID, Valid: true}
		}
		if !matter.Valid && input.AttachMatterID != "" {
			matter = sql.NullString{String: input.AttachMatterID, Valid: true}
		}
		if contact.Valid && contact.String != "" {
			var record coreContact
			if accessErr := s.call(ctx, http.MethodGet, "/api/v1/contacts/"+contact.String, v.Token, nil, &record); accessErr != nil {
				return accessErr
			}
		}
		if matter.Valid {
			if accessErr := s.matterVisible(ctx, v.Token, matter.String); accessErr != nil {
				return accessErr
			}
		}
		tx, txErr := s.c.DB.BeginTx(ctx, nil)
		if txErr != nil {
			return txErr
		}
		defer tx.Rollback()
		result, txErr := tx.ExecContext(ctx, `UPDATE retry_workflows SET principal=$2,input_sha256=$3 WHERE workflow_key=$1 AND principal=$4 AND input_sha256=$5`, key, "user:"+v.UserID, digest, owner, saved)
		if txErr != nil {
			return txErr
		}
		changed, txErr := result.RowsAffected()
		if txErr != nil {
			return txErr
		}
		if changed == int64(zero) {
			return retryConflict()
		}
		if _, txErr = tx.ExecContext(ctx, `INSERT INTO workflow_adoptions(id,workflow_key,from_principal,to_principal,adopted_at) VALUES ($1,$2,$3,$4,$5)`, newID(), key, owner, "user:"+v.UserID, s.now()); txErr != nil {
			return txErr
		}
		if txErr = tx.Commit(); txErr != nil {
			return txErr
		}
	}
	return nil
}

// Resolve the verified identity, never the context token itself: tokens rotate.
func (s *Server) retryPrincipal(ctx context.Context, tok string) (string, error) {
	if tok == "" {
		return "module:" + ID, nil
	}
	var identity struct {
		UserID string `json:"viewer_user_id"`
	}
	if err := s.call(ctx, http.MethodPost, "/api/v1/modules/"+ID+"/context-tokens/verify", tok, nil, &identity); err != nil {
		return "", err
	}
	if identity.UserID == "" {
		return "", errNoViewer
	}
	return "user:" + identity.UserID, nil
}

// Bind the original caller input before local substitutions or record writes.
// Public booking choices can change while an approved payment is recovered;
// their calendar operation already owns its create/move snapshots and keys.
func (s *Server) bindWorkflow(ctx context.Context, key, principal string, input any, legacy ...any) error {
	digest, err := inputDigest(input)
	if err != nil {
		return err
	}
	if _, err = s.c.DB.ExecContext(ctx, `INSERT INTO retry_workflows(workflow_key,principal,input_sha256) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, key, principal, digest); err != nil {
		return err
	}
	return s.checkWorkflow(ctx, key, principal, input, legacy...)
}

// A validation or duplicate-choice prompt has not started an intake yet.
func (s *Server) checkWorkflow(ctx context.Context, key, principal string, input any, legacy ...any) error {
	var owner, saved string
	err := s.c.DB.QueryRowContext(ctx, `SELECT principal,input_sha256 FROM retry_workflows WHERE workflow_key=$1`, key).Scan(&owner, &saved)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	digest, err := inputDigest(input)
	if err != nil {
		return err
	}
	if owner != principal {
		return retryConflict()
	}
	if saved != digest {
		for _, old := range legacy {
			oldDigest, err := inputDigest(old)
			if err != nil {
				return err
			}
			if saved == oldDigest {
				_, err := s.c.DB.ExecContext(ctx, `UPDATE retry_workflows SET input_sha256=$2 WHERE workflow_key=$1 AND principal=$3 AND input_sha256=$4`, key, digest, principal, saved)
				return err
			}
		}
		return retryConflict()
	}
	return nil
}

// Only server-derived fields belong in snapshots. Caller fields are rebuilt
// from the current input and checked by digest before any saved values are used.
func splitRequest(path string, body any) (map[string]json.RawMessage, map[string]json.RawMessage, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	var caller map[string]json.RawMessage
	if err = json.Unmarshal(raw, &caller); err != nil {
		return nil, nil, err
	}
	derived := map[string]json.RawMessage{}
	for field, value := range caller {
		server := strings.HasSuffix(field, "_id") && field != "practice_area_id"
		switch field {
		case "opened_on", "starts_at", "ends_at", "time_zone", "video", "location", "amount_cents", "provider_module_id":
			server = true
		}
		if (path == "/api/v1/payments" || path == "/api/v1/payments/processor-initializations") && field == "method" {
			server = true
		}
		if server {
			derived[field] = value
			delete(caller, field)
		}
	}
	return caller, derived, nil
}

// Processor authorization deliberately uses callHdr: hosted tokens never enter
// this table. Concurrent first requests commit one digest and derived snapshot.
func (s *Server) fixedRequest(ctx context.Context, method, path, tok, key string, body any) (json.RawMessage, error) {
	principal, err := s.retryPrincipal(ctx, tok)
	if err != nil {
		return nil, err
	}
	caller, derived, err := splitRequest(path, body)
	if err != nil {
		return nil, err
	}
	digest, err := inputDigest(caller)
	if err != nil {
		return nil, err
	}
	// Validate legacy caller fields before adopting only their server values.
	// This preserves pre-upgrade failed/lost sends without copying caller input.
	var legacy string
	err = s.c.DB.QueryRowContext(ctx, `SELECT body_json FROM fixed_requests WHERE method=$1 AND path=$2 AND idempotency_key=$3 AND NOT EXISTS (SELECT 1 FROM retry_requests WHERE principal=$4 AND method=$1 AND path=$2 AND idempotency_key=$3)`, method, path, key, principal).Scan(&legacy)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err == nil {
		oldCaller, oldDerived, splitErr := splitRequest(path, json.RawMessage(legacy))
		if splitErr != nil {
			return nil, splitErr
		}
		oldDigest, digestErr := inputDigest(oldCaller)
		if digestErr != nil {
			return nil, digestErr
		}
		if digest != oldDigest {
			return nil, retryConflict()
		}
		derived = oldDerived
	}
	raw, err := json.Marshal(derived)
	if err != nil {
		return nil, err
	}
	if _, err = s.c.DB.ExecContext(ctx, `INSERT INTO retry_requests(principal,method,path,idempotency_key,input_sha256,derived_json) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, principal, method, path, key, digest, string(raw)); err != nil {
		return nil, err
	}
	var savedDigest, saved string
	if err = s.c.DB.QueryRowContext(ctx, `SELECT input_sha256,derived_json FROM retry_requests WHERE principal=$1 AND method=$2 AND path=$3 AND idempotency_key=$4`, principal, method, path, key).Scan(&savedDigest, &saved); err != nil {
		return nil, err
	}
	if digest != savedDigest {
		return nil, retryConflict()
	}
	derived = map[string]json.RawMessage{}
	if err = json.Unmarshal([]byte(saved), &derived); err != nil {
		return nil, err
	}
	for field, value := range derived {
		caller[field] = value
	}
	return json.Marshal(caller)
}

type continuationTerms struct {
	Method   string
	Provider string
	Fee      int
}

func (s *Server) loadTerms(ctx context.Context, key string) (continuationTerms, bool, error) {
	var t continuationTerms
	err := s.c.DB.QueryRowContext(ctx, `SELECT payment_method,provider_module_id,amount_cents FROM continuation_decisions WHERE workflow_key=$1`, key).Scan(&t.Method, &t.Provider, &t.Fee)
	if err == sql.ErrNoRows {
		err = s.c.DB.QueryRowContext(ctx, `SELECT payment_method,provider_module_id,amount_cents FROM continuation_terms WHERE workflow_key=$1`, key).Scan(&t.Method, &t.Provider, &t.Fee)
	}
	if err == sql.ErrNoRows {
		return t, false, nil
	}
	return t, err == nil, err
}

// First-read backfill is used because module migrations may only create schema.
// New leads have a birth marker written in the same statement as their lead;
// new staff workflows are marked before creating any card intent.
const legacyContinuationSQL = `SELECT (SELECT opened_on::text FROM continuation_terms WHERE workflow_key=$1), (SELECT min(created_at) FROM (SELECT created_at FROM card_intents WHERE workflow_key=$1 UNION ALL SELECT created_at FROM leads WHERE left($1,7)='public:' AND id=substr($1,8)) AS sources)`

func (s *Server) prepareContinuation(ctx context.Context, tok, key string) error {
	var born bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM continuation_births WHERE workflow_key=$1)`, key).Scan(&born); err != nil || born {
		return err
	}
	var legacyDate sql.NullString
	var earliest sql.NullTime
	if err := s.c.DB.QueryRowContext(ctx, legacyContinuationSQL, key).Scan(&legacyDate, &earliest); err != nil {
		return err
	}
	date := legacyDate.String
	if date == "" && earliest.Valid {
		// Fail if the firm zone is unavailable: historical dates must not use UTC.
		zone, err := s.firmZone(ctx, tok)
		if err != nil {
			return err
		}
		loc, err := time.LoadLocation(zone)
		if err != nil {
			return err
		}
		date = earliest.Time.In(loc).Format(time.DateOnly)
	}
	if date != "" {
		if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO continuation_openings(workflow_key,opened_on) VALUES ($1,$2) ON CONFLICT DO NOTHING`, key, date); err != nil {
			return err
		}
	}
	_, err := s.c.DB.ExecContext(ctx, `INSERT INTO continuation_births(workflow_key) VALUES ($1) ON CONFLICT DO NOTHING`, key)
	return err
}

func (s *Server) saveTerms(ctx context.Context, tok, key, method, provider string, fee int) (continuationTerms, error) {
	if t, found, err := s.loadTerms(ctx, key); err != nil || found {
		return t, err
	}
	if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO continuation_decisions(workflow_key,payment_method,provider_module_id,amount_cents) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, key, method, provider, fee); err != nil {
		return continuationTerms{}, err
	}
	t, _, err := s.loadTerms(ctx, key)
	return t, err
}

// Called after card approval and immediately before the first record write.
func (s *Server) openingDate(ctx context.Context, tok, key string) (string, error) {
	var date string
	err := s.c.DB.QueryRowContext(ctx, `SELECT opened_on::text FROM continuation_openings WHERE workflow_key=$1`, key).Scan(&date)
	if err != sql.ErrNoRows {
		return date, err
	}
	zone, err := s.firmZone(ctx, tok)
	if err != nil {
		return "", err
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return "", err
	}
	if _, err = s.c.DB.ExecContext(ctx, `INSERT INTO continuation_openings(workflow_key,opened_on) VALUES ($1,$2) ON CONFLICT DO NOTHING`, key, s.now().In(loc).Format(time.DateOnly)); err != nil {
		return "", err
	}
	err = s.c.DB.QueryRowContext(ctx, `SELECT opened_on::text FROM continuation_openings WHERE workflow_key=$1`, key).Scan(&date)
	return date, err
}

func isInputCode(err error, code string) bool {
	var input *inputError
	return errors.As(err, &input) && input.Code == code
}
