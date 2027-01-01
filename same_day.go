package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// With same_day_approval on, nobody books today online until the firm says yes. A visitor
// who needs today asks for it without paying, staff approve or decline, and the emailed
// link opens that one day to that one person. Staff booking by hand are the approval.

// Hours of notice can't say this: a 4-hour notice still offers this afternoon.
const sameDayRefused = "We look at every same-day visit ourselves before we set it. Please choose another day, or call us and we'll see what we can do today."

var todayKey = ctxKey(three)

// withToday lets a booking use a time today: the firm approved it, staff are setting it, or
// the card was approved before the day turned.
func withToday(ctx context.Context) context.Context { return context.WithValue(ctx, todayKey, true) }

func todayOpen(ctx context.Context) bool {
	open, _ := ctx.Value(todayKey).(bool)
	return open
}

func firmDay(at time.Time, loc *time.Location) string { return at.In(loc).Format(time.DateOnly) }

// withApprovedDay opens today to someone the firm approved for it.
func (s *Server) withApprovedDay(ctx context.Context, p leadPayload) context.Context {
	if p.SameDay != "" && p.SameDay == firmDay(s.now(), s.location(ctx, "")) {
		return withToday(ctx)
	}
	return ctx
}

func (s *Server) sameDayRequest(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.publicPostToken(w, r); !ok {
		return
	}
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	lead, err := s.leadForStep(r, str(m, "lead_id"))
	if err == nil {
		err = s.bindToken(r, lead)
	}
	if err == nil && lead.Step != "lead" && lead.Step != "booking" {
		err = conflictErr("step_claimed", "This booking is already being processed.", nil)
	}
	if err == nil {
		err = s.askForToday(ctx, lead)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		q := url.Values{"lead": {lead.ID}, "step_token": {stepString(r)}, "asked": {"true"}}
		publicGo(w, r, "/p/intake/booking?"+q.Encode())
		return
	}
	message := s.clientWords(ctx, nil)["today_asked"]
	if previewNonce(ctx) != "" {
		message = "A preview sends no request. Your clients read: " + message
	}
	writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead.ID, "state": reviewWaiting, "message": message})
}

// askForToday puts a visitor on the firm's list once, and tells the firm at once.
func (s *Server) askForToday(ctx context.Context, lead leadRow) error {
	rules, err := s.rules(ctx)
	if err != nil {
		return err
	}
	if !rules.SameDayApproval {
		return unprocessable("Pick any open time below. There's no need to ask first.", nil)
	}
	if previewNonce(ctx) != "" {
		return nil
	}
	var p leadPayload
	if err := json.Unmarshal([]byte(lead.Payload), &p); err != nil {
		return err
	}
	if p.Free {
		return conflictErr("same_day_approval", sameDayRefused, nil)
	}
	var state string
	err = s.c.DB.QueryRowContext(ctx, `INSERT INTO same_day_requests(lead_id,state,created_at,updated_at) VALUES($1,$2,$3,$3) ON CONFLICT(lead_id) DO UPDATE SET lead_id=EXCLUDED.lead_id RETURNING state`, lead.ID, reviewWaiting, s.now()).Scan(&state)
	if err != nil {
		return err
	}
	if state == reviewDeclined {
		return conflictErr("same_day_declined", "We can't fit a visit in today. Please choose another day, or call us.", nil)
	}
	s.alertIntakeFollowup(ctx, "today:"+lead.ID, strings.TrimSpace(p.First+" "+p.Last)+" is asking to meet today. Approve or decline it on Intake home.", "/modules/intake/tabs/home")
	return nil
}

// askToday says whether a page offers to ask for today: the visitor is in a hurry, today
// has an open time, and the firm hasn't answered them yet.
func (s *Server) askToday(ctx context.Context, lead string) (bool, error) {
	var answered bool
	err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM same_day_requests WHERE lead_id=$1)`, lead).Scan(&answered)
	return !answered, err
}

// sameDayAPI lists the people waiting to hear about today, the longest wait first. One who
// booked another day meanwhile is off it.
func (s *Server) sameDayAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	rows, err := s.sameDayWaiting(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

func (s *Server) sameDayWaiting(ctx context.Context, v viewer) ([]map[string]any, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT d.lead_id,d.created_at,l.payload_json FROM same_day_requests d JOIN leads l ON l.id=d.lead_id WHERE d.state=$1 AND l.step_reached IN ('lead','booking') ORDER BY d.created_at,d.lead_id`, reviewWaiting)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	loc := s.location(ctx, v.Token)
	for rows.Next() {
		var id, raw string
		var at time.Time
		var p leadPayload
		if err := rows.Scan(&id, &at, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"lead_id": id, "name": strings.TrimSpace(p.First + " " + p.Last), "phone": p.Phone, "email": p.Email, "situation": p.Situation, "others": p.Others,
			"asked_at": at.UTC().Format(time.RFC3339), "date": at.In(loc).Format("Jan 2, 3:04 PM")})
	}
	return out, rows.Err()
}

// openedForToday says whether an approval already opened this person's contact and matter.
func (s *Server) openedForToday(ctx context.Context, lead string) (opened bool, err error) {
	err = s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM same_day_requests WHERE lead_id=$1 AND state=$2)`, lead, reviewAccepted).Scan(&opened)
	return opened, err
}

// waitingForToday reads a request that staff can still answer. The caller holds its claim.
func (s *Server) waitingForToday(ctx context.Context, id string, states ...string) (lead leadRow, p leadPayload, state string, err error) {
	err = s.c.DB.QueryRowContext(ctx, `SELECT state FROM same_day_requests WHERE lead_id=$1`, id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return lead, p, state, notFound()
	}
	if err != nil {
		return lead, p, state, err
	}
	if !slices.Contains(states, state) {
		return lead, p, state, conflictErr("already_decided", "This request was already answered.", nil)
	}
	if lead, err = s.loadLead(ctx, id); err != nil {
		return lead, p, state, err
	}
	if lead.Step != "lead" && lead.Step != "booking" {
		return lead, p, state, conflictErr("already_booked", "This person already picked a time.", nil)
	}
	err = json.Unmarshal([]byte(lead.Payload), &p)
	return lead, p, state, err
}

// approveSameDayAPI opens today to the person who asked and emails them a link. Sent again
// while they haven't booked, it makes a new link, good for the day it is sent.
func (s *Server) approveSameDayAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx, id := r.Context(), r.PathValue("id")
	// The booking itself runs under this claim too.
	key := "public:" + id
	if err := s.claimCall(ctx, key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer s.releaseCall(context.WithoutCancel(ctx), key)
	lead, p, state, err := s.waitingForToday(ctx, id, reviewWaiting, reviewAccepted)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := s.firmZone(ctx, ""); err != nil {
		s.fail(w, r, publicBookingPending())
		return
	}
	now := s.now().In(s.location(ctx, ""))
	p.SameDay, p.Emergency = firmDay(now, now.Location()), true
	// The email goes to a contact on a matter, so both are opened here. Paying finds them.
	contact := lead.ContactID.String
	if state == reviewWaiting {
		contact, err = s.openPublicMatter(ctx, lead, &p)
	} else {
		// The core may have forgotten that first request by now, so nothing is opened twice.
		var raw []byte
		if raw, err = json.Marshal(p); err == nil {
			_, err = s.c.DB.ExecContext(ctx, `UPDATE leads SET payload_json=$2,updated_at=$3 WHERE id=$1`, id, string(raw), s.now())
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	code, err := linkCode()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	midnight := time.Date(now.Year(), now.Month(), now.Day()+one, zero, zero, zero, zero, now.Location())
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE same_day_requests SET state=$2,link_hash=$3,link_expires_at=$4,mail_status='not_sent',decided_by=$5,decided_at=$6,updated_at=$6 WHERE lead_id=$1`,
		id, reviewAccepted, linkHash(code), midnight, v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.approvedPortalAccess(ctx, v, id, contact, p.Email, midnight)
	link := "https://" + firmHost(r) + "/p/intake/today?" + url.Values{"code": {code}}.Encode()
	firm := s.publicFirmDetails(ctx)
	words := s.clientWords(ctx, map[string]string{"firm": firm.Name, "first": p.First})
	out := map[string]any{"lead_id": id, "state": reviewAccepted, "sent": false, "link": link, "matter_id": p.MatterID, "message": "Approved, but the email didn't go. Call them, or send them this link yourself: " + link}
	if s.mailLink(ctx, v, p, contact, link, firm.Name+": we can see you today", words["today_mail"]) {
		if _, err := s.c.DB.ExecContext(ctx, `UPDATE same_day_requests SET mail_status='sent' WHERE lead_id=$1`, id); err != nil {
			s.c.Log.Print("intake: the email's outcome was not saved")
		}
		out["sent"], out["message"] = true, "Approved. They were emailed a link to pick a time today and pay. It stops working at midnight."
	}
	s.done(w, r, http.StatusOK, out)
}

// declineSameDayAPI keeps today closed to the person who asked. They can still pick
// another day online. Nothing is sent: a person in a hurry is better off with a call.
func (s *Server) declineSameDayAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx, id := r.Context(), r.PathValue("id")
	key := "public:" + id
	if err := s.claimCall(ctx, key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer s.releaseCall(context.WithoutCancel(ctx), key)
	_, p, _, err := s.waitingForToday(ctx, id, reviewWaiting)
	if err == nil {
		_, err = s.c.DB.ExecContext(ctx, `UPDATE same_day_requests SET state=$2,decided_by=$3,decided_at=$4,updated_at=$4 WHERE lead_id=$1`, id, reviewDeclined, v.UserID, s.now())
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"lead_id": id, "state": reviewDeclined, "message": "Declined. Nothing was sent, so please let " + strings.TrimSpace(p.First+" "+p.Last) + " know: " + showPhone(p.Phone) + ". They can still pick another day online."})
}

// publicToday is where the link in an approval lands. Opening it changes nothing, since
// mail programs open links on their own.
func (s *Server) publicToday(w http.ResponseWriter, r *http.Request) {
	s.publicPage(w, r, "public_today", "today")
}
