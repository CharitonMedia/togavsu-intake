package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Abandoned public bookings.
//
// A public intake saves its calendar request before the booking is confirmed. When
// the client stops there, the consult can sit on the firm's calendar with no booking
// behind it. The watch finds a lead with a saved calendar request, no booking and no
// activity for the configured wait, and notifies the admins once. An attorney, staff
// member or admin then finishes the booking or removes it from the calendar. Both run
// under the lead's own claim, so neither runs beside the client or each other.

type abandonedLead struct {
	ID      string
	Matter  sql.NullString
	Contact sql.NullString
	Payload string
	Updated time.Time
	Start   time.Time
	End     time.Time
	Event   sql.NullString
	Key     string
}

const abandonedColumns = `l.id,l.matter_id,l.contact_id,l.payload_json,l.updated_at,e.starts_at,e.ends_at,e.calendar_event_id,COALESCE(k.event_key,l.id || ':event')
 FROM leads l JOIN lead_calendar_events e ON e.lead_id=l.id LEFT JOIN lead_calendar_keys k ON k.lead_id=l.id
 WHERE NOT EXISTS(SELECT 1 FROM bookings b WHERE b.lead_id=l.id)`

func scanAbandoned(row rowScanner) (abandonedLead, error) {
	var a abandonedLead
	err := row.Scan(&a.ID, &a.Matter, &a.Contact, &a.Payload, &a.Updated, &a.Start, &a.End, &a.Event, &a.Key)
	return a, err
}

func (s *Server) abandonedWait(ctx context.Context) (int, error) {
	wait, err := s.intSetting(ctx, "abandoned_booking_minutes")
	if err != nil {
		return zero, err
	}
	if wait < one {
		return zero, unprocessable("Set a positive abandoned booking wait in Intake settings.", nil)
	}
	return wait, nil
}

func (s *Server) abandonedRows(ctx context.Context, limit int) ([]abandonedLead, error) {
	// Most of the time nothing is waiting, and the wait setting need not be read.
	var waiting bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM lead_calendar_events e WHERE NOT EXISTS(SELECT 1 FROM bookings b WHERE b.lead_id=e.lead_id))`).Scan(&waiting); err != nil || !waiting {
		return nil, err
	}
	wait, err := s.abandonedWait(ctx)
	if err != nil {
		return nil, err
	}
	query := `SELECT ` + abandonedColumns + ` AND l.updated_at<=$1 ORDER BY l.updated_at,l.id`
	args := []any{s.now().Add(-durationMinutes(wait))}
	if limit > zero {
		query += ` LIMIT $2`
		args = append(args, limit)
	}
	rows, err := s.c.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []abandonedLead
	for rows.Next() {
		a, err := scanAbandoned(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// watchAbandoned notifies the admins of each abandoned booking once. The claim is
// keyed by the calendar request, so a booking that is removed and later abandoned
// again by a returning client is a new notice. A failed notice is tried again.
func (s *Server) watchAbandoned(ctx context.Context) error {
	rows, err := s.abandonedRows(ctx, zero)
	if err != nil {
		return err
	}
	for _, a := range rows {
		s.alertIntakeFollowup(ctx, "abandoned:"+a.Key, "A public intake booking is on the calendar but was not finished. Open the lead to finish the booking or remove it from the calendar.", "/modules/intake/tabs/start?lead="+a.ID)
	}
	return nil
}

func (s *Server) abandonedView(v viewer, a abandonedLead, loc *time.Location) map[string]any {
	var payload map[string]any
	_ = json.Unmarshal([]byte(a.Payload), &payload)
	caller := parsePhone(payload)
	return map[string]any{
		"lead_id": a.ID, "name": firstNonEmpty(caller.First+" "+caller.Last, caller.Phone, "Caller details not entered"),
		"matter_id": a.Matter.String, "contact_id": a.Contact.String, "calendar_event_id": a.Event.String,
		"starts_at": a.Start, "ends_at": a.End, "appointment": a.Start.In(loc).Format("Monday, January 2, 2006 at 3:04 PM MST"),
		"last_activity_at": a.Updated, "date": a.Updated.In(loc).Format("Jan 2, 2006 3:04 PM MST"),
		"url": Prefix + "/lead?" + url.Values{"context": {v.Token}, "lead": {a.ID}}.Encode(),
	}
}

// abandonedBookings lists the abandoned bookings the viewer can see, oldest first, at
// most one list page.
func (s *Server) abandonedBookings(ctx context.Context, v viewer) ([]map[string]any, error) {
	size, err := s.intSetting(ctx, "intake_list_page_size")
	if err != nil {
		return nil, err
	}
	if size < one {
		return nil, unprocessable("Set a positive calls and leads page size in Intake settings.", nil)
	}
	rows, err := s.abandonedRows(ctx, size)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	if len(rows) == zero {
		return out, nil
	}
	labels := s.staffLabels(v)
	loc := s.location(ctx, v.Token)
	for _, a := range rows {
		if _, ok, err := labels.matter(ctx, a.Matter.String); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		if _, ok, err := labels.contact(ctx, a.Contact.String); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		out = append(out, s.abandonedView(v, a, loc))
	}
	return out, nil
}

// abandonedFor answers the lead's entry in the abandoned list, or nil.
func (s *Server) abandonedFor(ctx context.Context, v viewer, lead string) (map[string]any, error) {
	var saved bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM lead_calendar_events WHERE lead_id=$1)`, lead).Scan(&saved); err != nil || !saved {
		return nil, err
	}
	wait, err := s.abandonedWait(ctx)
	if err != nil {
		return nil, err
	}
	a, err := scanAbandoned(s.c.DB.QueryRowContext(ctx, `SELECT `+abandonedColumns+` AND l.id=$1 AND l.updated_at<=$2`, lead, s.now().Add(-durationMinutes(wait))))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.abandonedView(v, a, s.location(ctx, v.Token)), nil
}

func (s *Server) abandonedBookingsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	list, err := s.abandonedBookings(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"abandoned_bookings": list})
}

// claimAbandoned checks that the viewer can open the lead's records, takes the lead's
// claim and reads its calendar state under it. release must run when ok.
func (s *Server) claimAbandoned(ctx context.Context, v viewer, id string) (lead leadRow, state abandonedState, release func(), err error) {
	lead, err = s.loadLead(ctx, id)
	if err != nil {
		return lead, state, nil, err
	}
	var matter sql.NullString
	if err = s.c.DB.QueryRowContext(ctx, `SELECT matter_id FROM leads WHERE id=$1`, id).Scan(&matter); err != nil {
		return lead, state, nil, err
	}
	if err = s.handoffLinks(ctx, v, lead.ContactID.String, matter.String); err != nil {
		return lead, state, nil, err
	}
	key := "public:" + id
	if err = s.claimCall(ctx, key); err != nil {
		return lead, state, nil, err
	}
	release = func() {
		if err := s.releaseCall(context.WithoutCancel(ctx), key); err != nil {
			s.c.Log.Print("intake: abandoned booking claim release failed")
		}
	}
	defer func() {
		if err != nil {
			release()
			release = nil
		}
	}()
	// Read again under the claim: the client or another person may have acted.
	if lead, err = s.loadLead(ctx, id); err != nil {
		return lead, state, release, err
	}
	state, err = s.abandonedState(ctx, id)
	return lead, state, release, err
}

type abandonedState struct {
	Booked  bool
	Saved   bool // a calendar request is saved
	Removed bool // a person removed an earlier request from the calendar
	Idle    bool
	Updated time.Time
	Wait    int
	Event   sql.NullString
	Matter  sql.NullString
	Start   sql.NullTime
	End     sql.NullTime
}

func (s *Server) abandonedState(ctx context.Context, lead string) (abandonedState, error) {
	var st abandonedState
	wait, err := s.abandonedWait(ctx)
	if err != nil {
		return st, err
	}
	st.Wait = wait
	err = s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bookings b WHERE b.lead_id=l.id),
 EXISTS(SELECT 1 FROM lead_calendar_events e WHERE e.lead_id=l.id),
 EXISTS(SELECT 1 FROM lead_calendar_removals r WHERE r.lead_id=l.id),
 l.updated_at,e.calendar_event_id,l.matter_id,e.starts_at,e.ends_at FROM leads l LEFT JOIN lead_calendar_events e ON e.lead_id=l.id WHERE l.id=$1`, lead).Scan(&st.Booked, &st.Saved, &st.Removed, &st.Updated, &st.Event, &st.Matter, &st.Start, &st.End)
	if err == sql.ErrNoRows {
		return st, notFound()
	}
	st.Idle = !st.Updated.After(s.now().Add(-durationMinutes(wait)))
	return st, err
}

func (s *Server) calendarSaved(ctx context.Context, lead string) (bool, error) {
	var saved bool
	err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM lead_calendar_events WHERE lead_id=$1)`, lead).Scan(&saved)
	return saved, err
}

func (st abandonedState) active() error {
	return conflictErr("booking_active", "The client was active on this booking in the last "+strconvI(st.Wait)+" minutes. Wait until it has been idle that long, then try again.", nil)
}

// finishBookingAPI finishes an abandoned public booking for the client: it runs the
// rest of the client's own continuation under the same keys, so the records already
// made are returned and nothing is made twice. A card is never sent from here; an
// approved card is recorded from its stored approval.
func (s *Server) finishBookingAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := withoutPublicStep(r.Context())
	id := r.PathValue("id")
	in, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	lead, st, release, err := s.claimAbandoned(ctx, v, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer release()
	if st.Booked {
		// Someone finished it first, or the client came back and did.
		s.done(w, r, http.StatusOK, map[string]any{"lead_id": id, "matter_id": st.Matter.String, "booked": true, "replayed": true, "message": "This booking is already finished."})
		return
	}
	// A charge an admin confirmed in LawPay can only be finished here: the client's
	// own continuation cannot record its payment.
	_, confirmed, err := s.confirmedCharge(ctx, "public:"+id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !st.Saved && !confirmed {
		s.fail(w, r, conflictErr("booking_not_saved", "This lead has no saved calendar request to finish. If it was removed from the calendar, the client can book again or staff can take the call.", nil))
		return
	}
	if !st.Idle && !confirmed {
		s.fail(w, r, st.active())
		return
	}
	date, clock := str(in, "date"), str(in, "time")
	if (date == "") != (clock == "") {
		s.fail(w, r, unprocessable("Send both a date and a time for a new appointment, or neither.", nil))
		return
	}
	if date != "" && st.Saved {
		s.fail(w, r, unprocessable("This booking is already on the calendar. Finish it at its time, or remove it from the calendar.", nil))
		return
	}
	out, err := s.finishAbandoned(ctx, v, lead, date, clock)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out["booked"], out["message"] = true, "Booking finished."
	s.done(w, r, http.StatusOK, out)
}

func (s *Server) finishAbandoned(ctx context.Context, v viewer, lead leadRow, date, clock string) (map[string]any, error) {
	key := "public:" + lead.ID
	// A charge an admin confirmed is recorded as the person finishing the booking.
	ctx = withStaffToken(ctx, v.Token)
	var p leadPayload
	if err := json.Unmarshal([]byte(lead.Payload), &p); err != nil {
		return nil, err
	}
	if date != "" {
		// A new time the client agreed to, when the one they chose has gone.
		p.Date, p.Time = date, clock
	}
	terms, found, err := s.loadTerms(ctx, key)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, conflictErr("booking_not_ready", "This booking has no saved fee decision, so it can't be finished here. Remove it from the calendar and contact the client.", nil)
	}
	if terms.Method == "card" {
		approved, err := s.cardApproved(ctx, key)
		if err != nil {
			return nil, err
		}
		if !approved {
			return nil, conflictErr("payment_pending", "The card on this booking has no approved payment, so it can't be finished here. If the card has no final answer, an admin checks LawPay and records what it shows on the lead.", nil)
		}
	}
	// The client's time is checked again while this lead holds it. Its own calendar
	// event is left out of the check.
	if p.Format, p.Attorney, err = s.bookingChoice(ctx, "", p.Date, p.Format, p.Attorney); err != nil {
		return nil, err
	}
	if err := s.holdCheckedSlot(withToday(ctx), lead.ID, "", p.Date, p.Time, p.Format, p.Emergency, p.Attorney, lead.ID); err != nil {
		gone := isInputCode(err, "slot_unavailable") || isInputCode(err, "validation_failed") || isStatus(err, http.StatusUnprocessableEntity)
		if gone && date != "" {
			return nil, conflictErr("slot_unavailable", "That time is not available. Choose another date and time with the client.", nil)
		}
		if saved, lookupErr := s.calendarSaved(ctx, lead.ID); lookupErr != nil {
			return nil, lookupErr
		} else if gone && !saved {
			return nil, conflictErr("slot_unavailable", "The client's time is no longer available. Open the lead and finish the booking with a new date and time the client agrees to.", nil)
		}
		if gone {
			return nil, conflictErr("slot_unavailable", "The client's time is no longer available. Remove this booking from the calendar and contact the client to choose a new time.", nil)
		}
		return nil, err
	}
	out, err := s.finishPublic(ctx, lead, p, terms.Method, terms.Provider, terms.Fee)
	if err != nil {
		return nil, err
	}
	if terms.Method == "card" {
		if _, err := s.c.DB.ExecContext(ctx, `UPDATE card_attempts SET succeeded_at=$2 WHERE succeeded_at IS NULL AND id=(SELECT id FROM card_attempts WHERE lead_id=$1 ORDER BY attempted_at DESC,id DESC LIMIT 1)`, lead.ID, s.now()); err != nil {
			s.c.Log.Print("intake: completed card attempt update failed")
		}
	}
	// The matter's timeline names the person who finished it.
	if err := s.writeEvent(ctx, v.Token, lead.ID+":finished-by-staff", "intake.lead_recorded", str(out, "matter_id"), "Abandoned public intake booking finished by staff"); err != nil {
		s.c.Log.Print("intake: finished booking timeline entry failed; booking saved")
	}
	return out, nil
}

// removeBookingAPI takes an abandoned public booking off the calendar. The event is
// deleted in core as the signed-in person, then the lead forgets its calendar request
// and gets a new key for the next one, so a returning client books a new event instead
// of being handed the deleted one. The matter, contact and any payment stay.
func (s *Server) removeBookingAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := withoutPublicStep(r.Context())
	id := r.PathValue("id")
	_, st, unclaim, err := s.claimAbandoned(ctx, v, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer unclaim()
	if st.Booked {
		s.fail(w, r, conflictErr("booking_finished", "This booking was finished. Change or cancel the consult on the calendar.", nil))
		return
	}
	if !st.Saved {
		if st.Removed {
			s.done(w, r, http.StatusOK, map[string]any{"lead_id": id, "removed": true, "replayed": true, "message": "This booking was already removed from the calendar."})
			return
		}
		s.fail(w, r, conflictErr("booking_not_saved", "This lead has no saved calendar request to remove.", nil))
		return
	}
	if !st.Idle {
		s.fail(w, r, st.active())
		return
	}
	event := st.Event.String
	if !st.Event.Valid {
		// The event's id is not saved: the create request's answer never arrived, or an
		// earlier removal stopped part way. Repeating the request under its own key is
		// the only way to learn the id; core answers with the event it made, or makes
		// it now. Either way it is deleted next. The id is not saved again, because the
		// event may already be gone.
		if event, err = s.replayCalendarCreate(ctx, id, st.Matter.String, st.Start.Time, st.End.Time); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	// Core deletes the event's row, and Intake's own rows point at it. Let go of them
	// first. If Intake stops after this, the next try learns the id again as above.
	release, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer release.Rollback()
	if _, err := release.ExecContext(ctx, `UPDATE lead_calendar_events SET calendar_event_id=NULL WHERE lead_id=$1`, id); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := release.ExecContext(ctx, `DELETE FROM calendar_direct_links WHERE calendar_event_id=$1`, event); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := release.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.call(ctx, http.MethodDelete, "/api/v1/calendar-events/"+url.PathEscape(event), v.Token, nil, nil); err != nil {
		if !isStatus(err, http.StatusNotFound) {
			s.fail(w, r, err)
			return
		}
		// Already deleted, by an earlier try that stopped before Intake saved it or by
		// someone on the calendar. An event that still exists and this person can't
		// open is not theirs to remove.
		if readErr := s.call(ctx, http.MethodGet, "/api/v1/calendar-events/"+url.PathEscape(event), "", nil, nil); !isStatus(readErr, http.StatusNotFound) {
			if readErr == nil {
				readErr = forbidden()
			}
			s.fail(w, r, readErr)
			return
		}
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	for _, table := range []string{"lead_calendar_video_state", "lead_calendar_requests", "lead_calendar_events"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE lead_id=$1`, id); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM slot_holds WHERE owner=$1`, id); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO lead_calendar_keys(lead_id,event_key) VALUES ($1,$2) ON CONFLICT (lead_id) DO UPDATE SET event_key=EXCLUDED.event_key`, id, id+":event:"+newID()); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO lead_calendar_removals(id,lead_id,calendar_event_id,removed_by,removed_at) VALUES ($1,$2,$3,$4,$5)`, newID(), id, event, "user:"+v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	// A continuation that stopped while marked as processing lets the client book again.
	if _, err := tx.ExecContext(ctx, `UPDATE leads SET step_reached='booking' WHERE id=$1 AND step_reached='processing' AND paid=false`, id); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"lead_id": id, "calendar_event_id": event, "removed": true, "message": "Booking removed from the calendar."})
}

// calendarEventKey is the key of the lead's current calendar create request.
func (s *Server) calendarEventKey(ctx context.Context, lead string) (string, error) {
	var key string
	err := s.c.DB.QueryRowContext(ctx, `SELECT event_key FROM lead_calendar_keys WHERE lead_id=$1`, lead).Scan(&key)
	if err == sql.ErrNoRows {
		return lead + ":event", nil
	}
	if err == nil && !strings.HasPrefix(key, lead+":event") {
		err = conflictErr("idempotency_conflict", "This lead's calendar key is not its own. Ask an admin to review the lead.", nil)
	}
	return key, err
}
