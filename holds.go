package intake

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// All intake channels reserve overlapping intervals under one database lock. The
// reservation is durable across the processor call and retries; no event details
// are stored here. Expired abandoned reservations are pruned on acquisition.
func (s *Server) holdSlot(ctx context.Context, owner string, start time.Time, dur int) error {
	ttl, err := s.intSetting(ctx, "step_token_lifetime_minutes")
	if err != nil {
		return err
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('intake-slot-holds'))`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM slot_holds WHERE expires_at <= $1`, s.now()); err != nil {
		return err
	}
	end := start.Add(durationMinutes(dur))
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM slot_holds WHERE owner<>$1 AND starts_at<$3 AND ends_at>$2)`, owner, start, end).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return conflictErr("slot_unavailable", "that time is held", nil)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO slot_holds (owner,starts_at,ends_at,expires_at) VALUES ($1,$2,$3,$4) ON CONFLICT (owner) DO UPDATE SET starts_at=EXCLUDED.starts_at,ends_at=EXCLUDED.ends_at,expires_at=EXCLUDED.expires_at`, owner, start, end, s.now().Add(durationMinutes(ttl))); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) releaseSlot(ctx context.Context, owner string) error {
	_, err := s.c.DB.ExecContext(ctx, `DELETE FROM slot_holds WHERE owner=$1`, owner)
	return err
}

func (s *Server) releaseInvalidSlot(ctx context.Context, owner string, err error) error {
	if isInputCode(err, "slot_unavailable") || isInputCode(err, "same_day_approval") || isInputCode(err, "validation_failed") || isStatus(err, http.StatusUnprocessableEntity) {
		return errors.Join(err, s.releaseSlot(context.WithoutCancel(ctx), owner))
	}
	return err
}

// Recheck the calendar while this workflow owns the hold. A previous offer may
// have become stale after another workflow finished and released its hold.
func (s *Server) holdCheckedSlot(ctx context.Context, owner, tok, date, clock, format string, emergency bool, attorney string, eventLead ...string) error {
	start, dur, err := s.slotInstant(ctx, tok, date, clock, emergency)
	if err != nil {
		return err
	}
	if err := s.holdSlot(ctx, owner, start, dur); err != nil {
		return err
	}
	if len(eventLead) > zero {
		ownEvent, err := s.recoverPublicCalendarEvent(ctx, eventLead[zero])
		if err != nil {
			return s.releaseInvalidSlot(ctx, owner, err)
		}
		if ownEvent != "" {
			ctx = context.WithValue(ctx, bookingEventKey, ownEvent)
		}
	}
	if err := s.slotAllowed(ctx, tok, date, clock, format, emergency, attorney); err != nil {
		return s.releaseInvalidSlot(ctx, owner, err)
	}
	return nil
}

func (s *Server) claimCall(ctx context.Context, key string) (resultErr error) {
	if _, active := s.calls.LoadOrStore(key, struct{}{}); active {
		return callProcessing()
	}
	var lease *pgx.Conn
	defer func() {
		if resultErr != nil {
			if lease != nil {
				resultErr = errors.Join(resultErr, lease.Close(context.WithoutCancel(ctx)))
			}
			s.calls.Delete(key)
		}
	}()
	// Use a separate session for liveness, leaving the workflow pool free even
	// when it has only one connection. PostgreSQL drops this session's locks
	// on process death; no timestamp, heartbeat or claim expiry is needed.
	var err error
	lease, err = s.callLease(ctx)
	if err != nil {
		return err
	}
	var acquired bool
	if err := lease.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, "intake-live-call:"+key).Scan(&acquired); err != nil {
		return err
	}
	if !acquired {
		return callProcessing()
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "intake-call:"+key); err != nil {
		return err
	}
	// The session lock proves that no live request owns this key, including
	// requests in another module process. Recover any abandoned persistent row.
	if _, err := tx.ExecContext(ctx, `DELETE FROM call_claims WHERE idempotency_key=$1`, key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO call_claims(idempotency_key) VALUES ($1)`, key); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.calls.Store(key, lease)
	return nil
}

func callProcessing() error {
	return conflictErr("call_processing", "This intake call is already being processed. Retry with the same key.", nil)
}

// Clone only the module's own PostgreSQL connection configuration in memory.
// No credentials leave the driver or get stored in a table, file or log.
func (s *Server) callLease(ctx context.Context) (*pgx.Conn, error) {
	conn, err := s.c.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var cfg *pgx.ConnConfig
	err = conn.Raw(func(driverConn any) error {
		pg, ok := driverConn.(*stdlib.Conn)
		if !ok {
			return errors.New("intake: phone claims require the PostgreSQL driver")
		}
		cfg = pg.Conn().Config().Copy()
		return nil
	})
	err = errors.Join(err, conn.Close())
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func (s *Server) releaseCall(ctx context.Context, key string) (resultErr error) {
	defer s.calls.Delete(key)
	if value, ok := s.calls.Load(key); ok {
		lease := value.(*pgx.Conn)
		defer func() {
			resultErr = errors.Join(resultErr, lease.Close(context.WithoutCancel(ctx)))
		}()
	}
	_, resultErr = s.c.DB.ExecContext(ctx, `DELETE FROM call_claims WHERE idempotency_key=$1`, key)
	return resultErr
}
