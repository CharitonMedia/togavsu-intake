package intake

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Handing an unfinished staff intake to another attorney, staff member or admin.
//
// Core ties each saved request to the person it was made for, so the new person's
// repeat of a contact, matter, event or payment request would be refused. Core's
// adoptIntakeWorkflow moves the right to repeat those requests. Intake asks core first
// and changes its own owner only after core agrees.

const adoptWorkflowPath = "/api/v1/intake-workflow-adoptions"

// Core accepts at most this many saved requests in one hand-over.
var adoptRequestLimit = five * ten

// savedRequest names one request core may hold a saved answer for.
type savedRequest struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Key    string `json:"idempotency_key"`
}

// Every keyed core write a staff phone intake makes under its own key.
var workflowRequestSuffix = regexp.MustCompile(`^(contact|phone|email|matter|party|event|note|timeline|portal|pay|processor-recording|matter-intake|pro-bono|attach|conflict:[0-9]+)$`)

// workflowRequests lists the requests this intake saved before sending them to core:
// the owner's rows in retry_requests, and the older rows in fixed_requests that have
// no owner. A request saved here may never have reached core; core reports that one
// as not found and moves the rest.
func (s *Server) workflowRequests(ctx context.Context, key, owner string) ([]savedRequest, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT method,path,idempotency_key FROM retry_requests WHERE principal=$2 AND left(idempotency_key,length($1)+1)=$1 || ':'
 UNION SELECT method,path,idempotency_key FROM fixed_requests WHERE left(idempotency_key,length($1)+1)=$1 || ':'
 ORDER BY 3,2,1`, key, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []savedRequest
	for rows.Next() {
		var r savedRequest
		if err := rows.Scan(&r.Method, &r.Path, &r.Key); err != nil {
			return nil, err
		}
		// Another intake's key may begin with this one. Keep only this intake's steps.
		if workflowRequestSuffix.MatchString(strings.TrimPrefix(r.Key, key+":")) {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

type adoptionAttempt struct {
	To      string
	Started time.Time
}

func (s *Server) adoptionAttempts(ctx context.Context, key string) ([]adoptionAttempt, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT to_principal,started_at FROM adoption_attempts WHERE workflow_key=$1 ORDER BY started_at,to_principal`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []adoptionAttempt
	for rows.Next() {
		var a adoptionAttempt
		if err := rows.Scan(&a.To, &a.Started); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// coreAdopt asks core to move the saved requests from the original person to the
// signed-in one. Core moves all of them or none, and repeating the call changes nothing.
func (s *Server) coreAdopt(ctx context.Context, tok, original string, requests []savedRequest) error {
	return s.call(ctx, http.MethodPost, adoptWorkflowPath, tok, map[string]any{
		"original_user_id": strings.TrimPrefix(original, "user:"), "requests": requests,
	}, nil)
}

// adoptionRefused reports core's 403: a saved request belongs to someone other than
// the two people named, or the signed-in person cannot open a record it made. Nothing
// moved. Core gives both the same code, so the caller tries the next possible holder.
func adoptionRefused(err error) bool {
	return isStatus(err, http.StatusForbidden)
}

// adoptionRefusal turns core's answer into what staff should do next. Nothing moved,
// and the card is never charged again.
func adoptionRefusal(err error) error {
	var ce *coreError
	if !errors.As(err, &ce) || ce.Status < http.StatusBadRequest || ce.Status >= http.StatusInternalServerError {
		// Core did not answer. The caller reports an incomplete intake to retry.
		return err
	}
	if ce.Code == "request_in_progress" {
		return conflictErr("workflow_adoption_busy", "The card was approved. A step of this intake is still being saved. Wait a minute, then retry with the same details. Do not pay again.", nil)
	}
	reason := ""
	if ce.Status == http.StatusForbidden && ce.Detail != "" {
		reason = " " + strings.TrimSpace(ce.Detail)
	}
	return conflictErr("workflow_adoption_refused", "The card was approved, but this unfinished intake was not moved to you."+reason+" Ask the staff member who started it to retry it with the same details, or ask an admin to review it. Do not pay again.", nil)
}

// adoptInCore moves the intake's saved requests in core to the signed-in person. They
// are the owner's, unless an earlier hand-over reached core and Intake stopped before
// saving it: then core's requests already belong to that hand-over's person, so they
// move from there. Asking core again for a move it already made changes nothing.
func (s *Server) adoptInCore(ctx context.Context, v viewer, key, owner string, requests []savedRequest) error {
	me := "user:" + v.UserID
	if len(requests) > adoptRequestLimit {
		return conflictErr("workflow_adoption_refused", "The card was approved, but this unfinished intake has too many saved steps to move to you. Ask the staff member who started it to retry it with the same details. Do not pay again.", nil)
	}
	// Saved before core is asked, so a stop after core's answer is finished next time.
	if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO adoption_attempts(workflow_key,from_principal,to_principal,started_at) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, key, owner, me, s.now()); err != nil {
		return err
	}
	attempts, err := s.adoptionAttempts(ctx, key)
	if err != nil {
		return err
	}
	holders := []string{owner}
	for _, a := range attempts {
		if a.To != me && a.To != owner {
			holders = append(holders, a.To)
		}
	}
	var refusal error
	for _, holder := range holders {
		refusal = s.coreAdopt(ctx, v.Token, holder, requests)
		if refusal == nil {
			return nil
		}
		if !adoptionRefused(refusal) {
			break
		}
	}
	return adoptionRefusal(refusal)
}

// settleAdoption runs when the signed-in person already owns the intake in Intake. If
// someone else's hand-over reached core and Intake stopped before saving it, core's
// requests belong to that person, so this person takes them back before continuing.
// When that hand-over never reached core, core answers that this person already holds
// the requests and moves nothing. Intake's owner does not change either way, so Intake
// writes no audit row; core audits each move it makes.
func (s *Server) settleAdoption(ctx context.Context, v viewer, key string) error {
	me := "user:" + v.UserID
	attempts, err := s.adoptionAttempts(ctx, key)
	if err != nil || len(attempts) == zero {
		return err
	}
	requests, err := s.workflowRequests(ctx, key, me)
	if err != nil {
		return err
	}
	if len(requests) > zero && len(requests) <= adoptRequestLimit {
		var refusal error
		settled := false
		for _, a := range attempts {
			if a.To == me {
				continue
			}
			refusal = s.coreAdopt(ctx, v.Token, a.To, requests)
			if refusal == nil {
				settled = true
				break
			}
			if !adoptionRefused(refusal) {
				return adoptionRefusal(refusal)
			}
		}
		if !settled && refusal != nil {
			return adoptionRefusal(refusal)
		}
	}
	_, err = s.c.DB.ExecContext(ctx, `DELETE FROM adoption_attempts WHERE workflow_key=$1`, key)
	return err
}

func auditAdoption(ctx context.Context, tx *sql.Tx, key, from, to string, at time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO workflow_adoptions(id,workflow_key,from_principal,to_principal,adopted_at) VALUES ($1,$2,$3,$4,$5)`, newID(), key, from, to, at)
	return err
}

// moveRequests gives the owner's saved request rows to the new person, in the
// transaction that changes the owner. The owner's row is the one core answered.
func moveRequests(ctx context.Context, tx *sql.Tx, owner, to string, requests []savedRequest) error {
	for _, r := range requests {
		var owned bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM retry_requests WHERE principal=$1 AND method=$2 AND path=$3 AND idempotency_key=$4)`, owner, r.Method, r.Path, r.Key).Scan(&owned); err != nil {
			return err
		}
		if !owned {
			continue // an older row in fixed_requests, which has no owner
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM retry_requests WHERE principal=$1 AND method=$2 AND path=$3 AND idempotency_key=$4`, to, r.Method, r.Path, r.Key); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE retry_requests SET principal=$1 WHERE principal=$2 AND method=$3 AND path=$4 AND idempotency_key=$5`, to, owner, r.Method, r.Path, r.Key); err != nil {
			return err
		}
	}
	return nil
}

// adoptSavedRequest hands one saved request to the signed-in person when it is still
// saved under the staff member who first sent it. The video link update is keyed by
// its calendar event, not by the intake, so it cannot be listed until the event is
// known: it is handed over here, just before it is sent again. Asking core again for
// a move it already made changes nothing, so a stop before the row moves is finished
// by the next try.
func (s *Server) adoptSavedRequest(ctx context.Context, tok string, r savedRequest) error {
	me, err := s.retryPrincipal(ctx, tok)
	if err != nil || !strings.HasPrefix(me, "user:") {
		return err
	}
	var holder string
	err = s.c.DB.QueryRowContext(ctx, `SELECT o.principal FROM retry_requests o WHERE o.method=$1 AND o.path=$2 AND o.idempotency_key=$3 AND o.principal<>$4 AND left(o.principal,5)='user:'
 AND NOT EXISTS(SELECT 1 FROM retry_requests m WHERE m.principal=$4 AND m.method=$1 AND m.path=$2 AND m.idempotency_key=$3) ORDER BY o.principal LIMIT 1`, r.Method, r.Path, r.Key, me).Scan(&holder)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.coreAdopt(ctx, tok, holder, []savedRequest{r}); err != nil {
		return adoptionRefusal(err)
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := moveRequests(ctx, tx, holder, me, []savedRequest{r}); err != nil {
		return err
	}
	return tx.Commit()
}
