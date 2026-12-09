package intake

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

func (s *Server) cardApproved(ctx context.Context, key string) (bool, error) {
	var approved bool
	err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_intents WHERE workflow_key=$1 AND NULLIF(result_json,'')::jsonb->>'status'='approved')`, key).Scan(&approved)
	return approved, err
}

// Conflicts also need attention on completed replays. One durable claim per
// approved intent avoids duplicate notices; failed delivery remains retryable.
func (s *Server) alertWorkflowConflict(ctx context.Context, key string) error {
	var id string
	err := s.c.DB.QueryRowContext(ctx, `INSERT INTO outage_alerts(id,claimed_at)
 SELECT 'continuation:conflict:' || intent_id,$2 FROM card_intents
 WHERE workflow_key=$1 AND NULLIF(result_json,'')::jsonb->>'status'='approved'
 ON CONFLICT DO NOTHING RETURNING id`, key, s.now()).Scan(&id)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.notifyAdmins(withoutPublicStep(ctx), "Card approved but intake retry conflicts; review the workflow owner and original details", "/modules/intake/tabs/home"); err != nil {
		_, cleanupErr := s.c.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM outage_alerts WHERE id=$1`, id)
		return errors.Join(err, cleanupErr)
	}
	return nil
}

// A paid staff intake whose booked time was taken before a retry needs a new
// time. One durable claim per approved intent; failed delivery stays retryable.
func (s *Server) alertApprovedSlotTaken(ctx context.Context, key string) error {
	var id string
	err := s.c.DB.QueryRowContext(ctx, `INSERT INTO outage_alerts(id,claimed_at)
 SELECT 'continuation:slot:' || intent_id,$2 FROM card_intents
 WHERE workflow_key=$1 AND NULLIF(result_json,'')::jsonb->>'status'='approved'
 AND NOT EXISTS(SELECT 1 FROM intake_calls c WHERE c.idempotency_key=$1 AND c.matter_id IS NOT NULL)
 ON CONFLICT DO NOTHING RETURNING id`, key, s.now()).Scan(&id)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.notifyAdmins(withoutPublicStep(ctx), "Card approved but the consult time was taken; staff must book a new time", "/modules/intake/tabs/home"); err != nil {
		_, cleanupErr := s.c.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM outage_alerts WHERE id=$1`, id)
		return errors.Join(err, cleanupErr)
	}
	return nil
}

// One claim per lead, shared by immediate notices and periodic reminders. The
// outage watcher uses separate claims. Resolution and completion are rechecked
// under the same lock before any reminder is claimed.
func (s *Server) alertApprovedLead(ctx context.Context, lead, title string) error {
	return s.alertCardContinuation(ctx, "public:"+lead, title)
}

func (s *Server) alertCardContinuation(ctx context.Context, key, title string) error {
	window, err := s.intSetting(ctx, "payment_outage_alert_window_hours")
	if err != nil {
		return err
	}
	if window < one {
		return unprocessable("The payment outage alert window must be positive.", nil)
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lead := strings.TrimPrefix(key, "public:")
	id := "continuation:" + lead
	if !strings.HasPrefix(key, "public:") {
		id = "continuation:staff:" + key
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "intake-alert:"+id); err != nil {
		return err
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_intents i
 WHERE i.workflow_key=$1 AND (
 NULLIF(i.result_json,'')::jsonb->>'status'='approved' OR
 (COALESCE(NULLIF(i.result_json,'')::jsonb->>'status','') IN ('','pending') AND EXISTS(SELECT 1 FROM card_tokens t WHERE t.workflow_key=i.workflow_key)))
 AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id)
 AND NOT EXISTS(SELECT 1 FROM intake_calls c WHERE c.idempotency_key=i.workflow_key AND c.matter_id IS NOT NULL)
 AND ($2 OR EXISTS(SELECT 1 FROM leads l WHERE l.id=$3 AND l.paid=false AND l.step_reached NOT IN ('paid','booked')
 AND NOT EXISTS(SELECT 1 FROM approval_resolutions r WHERE r.lead_id=l.id))))`, key, !strings.HasPrefix(key, "public:"), lead).Scan(&active); err != nil {
		return err
	}
	if !active {
		return nil
	}
	var claimed string
	err = tx.QueryRowContext(ctx, `INSERT INTO outage_alerts(id,claimed_at) VALUES ($1,$2)
 ON CONFLICT (id) DO UPDATE SET claimed_at=EXCLUDED.claimed_at WHERE outage_alerts.claimed_at<=$3 RETURNING id`, id, s.now(), s.now().Add(-durationMinutes(window*sixty))).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := s.notifyAdmins(withoutPublicStep(ctx), title, "/modules/intake/tabs/home"); err != nil {
		_, cleanupErr := s.c.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM outage_alerts WHERE id=$1`, id)
		return errors.Join(err, cleanupErr)
	}
	return nil
}

func (s *Server) resolveApprovalAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	lead, err := s.loadLead(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	key := "public:" + lead.ID
	if err := s.claimCall(ctx, key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer func() {
		if err := s.releaseCall(context.WithoutCancel(ctx), key); err != nil {
			s.c.Log.Print("intake: approval resolution claim release failed")
		}
	}()
	// Apply the same matter visibility rule as the Leads list, including partial
	// continuations that already have a matter but no booking.
	var matter sql.NullString
	if err := s.c.DB.QueryRowContext(ctx, `SELECT matter_id FROM leads WHERE id=$1`, lead.ID).Scan(&matter); err != nil {
		s.fail(w, r, err)
		return
	}
	if matter.Valid {
		if err := s.matterVisible(ctx, v.Token, matter.String); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "intake-alert:continuation:"+lead.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	var resolvable bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_intents i WHERE workflow_key=$1 AND (NULLIF(result_json,'')::jsonb->>'status'='approved' OR EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id)))`, key).Scan(&resolvable); err != nil {
		s.fail(w, r, err)
		return
	}
	if !resolvable {
		s.fail(w, r, notFound())
		return
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO approval_resolutions(lead_id,resolved_by,resolved_at) VALUES ($1,$2,$3) ON CONFLICT (lead_id) DO NOTHING`, lead.ID, v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"lead_id": lead.ID, "resolved": true})
}

// A rejected authorize gets one notice per intent. It never becomes a pending
// charge, and the normal outage reminder window does not re-send this notice.
func (s *Server) alertCardRejection(ctx context.Context, key, intent string) error {
	id := "continuation:rejected:" + intent
	var notify bool
	err := s.c.DB.QueryRowContext(ctx, `INSERT INTO outage_alerts(id,claimed_at)
 SELECT $1,$2 WHERE EXISTS(SELECT 1 FROM card_rejections r WHERE r.workflow_key=$3 AND r.intent_id=$4)
 ON CONFLICT (id) DO NOTHING
 RETURNING ($5 OR EXISTS(SELECT 1 FROM leads l WHERE l.id=$6 AND l.paid=false AND l.step_reached NOT IN ('paid','booked')
 AND NOT EXISTS(SELECT 1 FROM approval_resolutions a WHERE a.lead_id=l.id)))`, id, s.now(), key, intent, !strings.HasPrefix(key, "public:"), strings.TrimPrefix(key, "public:")).Scan(&notify)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Paid/resolved leads keep the permanent claim too, so the watch does not
	// repeatedly reconsider suppressed notices from their rejection history.
	if !notify {
		return nil
	}
	if err := s.notifyAdmins(withoutPublicStep(ctx), "Card could not be processed; review intake", "/modules/intake/tabs/home"); err != nil {
		_, cleanupErr := s.c.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM outage_alerts WHERE id=$1`, id)
		return errors.Join(err, cleanupErr)
	}
	return nil
}

// Retry undelivered rejection notices after a restart without treating them as
// pending processor work. The permanent per-intent claim suppresses repeats.
func (s *Server) watchCardRejections(ctx context.Context) error {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT r.workflow_key,r.intent_id FROM card_rejections r
 WHERE NOT EXISTS(SELECT 1 FROM outage_alerts a WHERE a.id='continuation:rejected:' || r.intent_id)`)
	if err != nil {
		return err
	}
	var attempts []struct{ key, intent string }
	for rows.Next() {
		var attempt struct{ key, intent string }
		if err := rows.Scan(&attempt.key, &attempt.intent); err != nil {
			rows.Close()
			return err
		}
		attempts = append(attempts, attempt)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var alertErr error
	for _, attempt := range attempts {
		alertErr = errors.Join(alertErr, s.alertCardRejection(ctx, attempt.key, attempt.intent))
	}
	return alertErr
}

// Unpaid public bookings need staff follow-up, including missing core prices.
func (s *Server) alertPublicFeeDue(ctx context.Context, lead string) error {
	id := "continuation:fee-due:" + lead
	res, err := s.c.DB.ExecContext(ctx, `INSERT INTO outage_alerts(id,claimed_at) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, s.now())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == int64(zero) {
		return err
	}
	if err := s.notifyAdmins(withoutPublicStep(ctx), "Public intake booked; contact the client about the consultation fee", "/modules/intake/tabs/home"); err != nil {
		_, cleanupErr := s.c.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM outage_alerts WHERE id=$1`, id)
		return errors.Join(err, cleanupErr)
	}
	return nil
}
