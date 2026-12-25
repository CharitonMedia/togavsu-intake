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
// and no payment is taken again.
func adoptionRefusal(err error) error {
	var ce *coreError
	if !errors.As(err, &ce) || ce.Status < http.StatusBadRequest || ce.Status >= http.StatusInternalServerError {
		// Core did not answer. The caller reports an incomplete intake to retry.
		return err
	}
	if ce.Code == "request_in_progress" {
		return conflictErr("workflow_adoption_busy", "A step of this intake is still being saved. Wait a minute, then retry with the same details. Do not pay again.", nil)
	}
	reason := ""
	if ce.Status == http.StatusForbidden && ce.Detail != "" {
		reason = " " + strings.TrimSpace(ce.Detail)
	}
	return conflictErr("workflow_adoption_refused", "This unfinished intake was not moved to you."+reason+" Ask the staff member who started it to retry it with the same details, or ask an admin to review it. Do not pay again.", nil)
}

// adoptInCore moves the intake's saved requests in core to the signed-in person. They
// are the owner's, unless an earlier hand-over reached core and Intake stopped before
// saving it: then core's requests already belong to that hand-over's person, so they
// move from there. Asking core again for a move it already made changes nothing.
func (s *Server) adoptInCore(ctx context.Context, v viewer, key, owner string, requests []savedRequest) error {
	me := "user:" + v.UserID
	if len(requests) > adoptRequestLimit {
		return conflictErr("workflow_adoption_refused", "This unfinished intake has too many saved steps to move to you. Ask the staff member who started it to retry it with the same details. Do not pay again.", nil)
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

// requestAttempts lists the people a hand-over of one saved request was started for
// and not yet saved, oldest first.
func (s *Server) requestAttempts(ctx context.Context, r savedRequest) ([]string, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT to_principal FROM request_adoption_attempts WHERE method=$1 AND path=$2 AND idempotency_key=$3 ORDER BY started_at,to_principal`, r.Method, r.Path, r.Key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var to string
		if err := rows.Scan(&to); err != nil {
			return nil, err
		}
		out = append(out, to)
	}
	return out, rows.Err()
}

// adoptSavedRequest hands one saved request to the signed-in person when it is still
// saved under the staff member who first sent it. The video link update is keyed by
// its calendar event, not by the intake, so it cannot be listed until the event is
// known: it is handed over here, just before it is sent again.
//
// The attempt is saved before core is asked. If Intake stops after core's answer and
// before the row moves, core's request belongs to that attempt's person while Intake
// still names the earlier one. The next try finishes the job, whoever makes it: the
// same person repeats the call, which changes nothing in core; the person Intake still
// names takes the request back; a third person takes it from whoever core gave it to.
func (s *Server) adoptSavedRequest(ctx context.Context, tok string, r savedRequest) error {
	me, err := s.retryPrincipal(ctx, tok)
	if err != nil || !strings.HasPrefix(me, "user:") {
		return err
	}
	// The signed-in person's own row comes first: it is the one they will send again.
	var holder string
	err = s.c.DB.QueryRowContext(ctx, `SELECT principal FROM retry_requests WHERE method=$1 AND path=$2 AND idempotency_key=$3 AND left(principal,5)='user:'
 ORDER BY principal=$4 DESC, principal LIMIT 1`, r.Method, r.Path, r.Key, me).Scan(&holder)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	var holders []string
	if holder != me {
		// Saved before core is asked, so a stop after core's answer is finished next time.
		if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO request_adoption_attempts(method,path,idempotency_key,from_principal,to_principal,started_at) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, r.Method, r.Path, r.Key, holder, me, s.now()); err != nil {
			return err
		}
		holders = append(holders, holder)
	}
	attempts, err := s.requestAttempts(ctx, r)
	if err != nil {
		return err
	}
	for _, to := range attempts {
		if to != me && to != holder {
			holders = append(holders, to)
		}
	}
	// The person's own row with no hand-over left unfinished: nothing to ask core.
	if len(holders) == zero && len(attempts) == zero {
		return nil
	}
	// Core refuses a move from someone who does not hold the request and moves nothing,
	// so each possible holder is tried in turn. When the signed-in person already holds
	// it in core, core agrees and changes nothing.
	only := []savedRequest{r}
	for _, from := range holders {
		refusal := s.coreAdopt(ctx, tok, from, only)
		if refusal == nil {
			break
		}
		if !adoptionRefused(refusal) || from == holders[len(holders)-one] {
			// The attempt row stays, so the next try can still finish the job.
			return adoptionRefusal(refusal)
		}
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if holder != me {
		if err := moveRequests(ctx, tx, holder, me, only); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM request_adoption_attempts WHERE method=$1 AND path=$2 AND idempotency_key=$3`, r.Method, r.Path, r.Key); err != nil {
		return err
	}
	return tx.Commit()
}

// cardUnsettled reports a card attempt that was sent and has no final answer yet:
// not approved, not declined and not refused before it reached the processor.
func (s *Server) cardUnsettled(ctx context.Context, key string) (bool, error) {
	var unsettled bool
	err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_intents i WHERE i.workflow_key=$1
 AND COALESCE(NULLIF(i.result_json,'')::jsonb->>'status','') NOT IN ('approved','declined')
 AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id)
 AND EXISTS(SELECT 1 FROM card_tokens t WHERE t.workflow_key=i.workflow_key))`, key).Scan(&unsettled)
	return unsettled, err
}

func adoptionCardPending(lawPay bool) error {
	if lawPay {
		return conflictErr("workflow_adoption_card_pending", "A card attempt on this intake has no final answer yet. Ask an admin to check LawPay and record what it shows from the Unfinished list; the intake can then be finished. Do not pay again.", nil)
	}
	return conflictErr("workflow_adoption_card_pending", "A card attempt on this intake has no final answer yet, so it stays with the staff member who started it. Ask them to retry it with the same details, or wait for the processor to answer. Do not pay again.", nil)
}
