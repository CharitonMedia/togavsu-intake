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

// Unfinished staff phone intakes.
//
// The entered details are saved under the intake's key before the first charge or
// core write, so a call that stops part way can be found and finished by the person
// who started it or by another attorney, staff member or admin. The card token and
// the amount are never saved. The row is deleted when the intake is saved, when a
// card attempt ends in a confirmed decline or refusal, and when an admin dismisses it.

type callDraft struct {
	ID        string
	Key       string
	StartedBy string
	Input     phoneRequest
	Created   time.Time
	Updated   time.Time
}

// draftInput is what is saved: the details as entered, without the card token or any
// amount. The appointment is kept as the firm's date and clock time, as the form sends it.
func draftInput(entered phoneRequest, date, clock string) phoneRequest {
	entered.PaymentToken = ""
	entered.AmountCents, entered.AmountSet = zero, false
	entered.StartsAt = ""
	entered.Date, entered.Time = date, clock
	return entered
}

func (s *Server) saveDraft(ctx context.Context, v viewer, in phoneRequest) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	_, err = s.c.DB.ExecContext(ctx, `INSERT INTO call_drafts(id,workflow_key,started_by,input_json,created_at,updated_at) VALUES ($1,$2,$3,$4,$5,$5)
 ON CONFLICT (workflow_key) DO UPDATE SET input_json=EXCLUDED.input_json,updated_at=EXCLUDED.updated_at`, newID(), in.IdempotencyKey, "user:"+v.UserID, string(raw), s.now())
	return err
}

func (s *Server) deleteDraft(ctx context.Context, key string) error {
	_, err := s.c.DB.ExecContext(ctx, `DELETE FROM call_drafts WHERE workflow_key=$1`, key)
	return err
}

const draftColumns = `d.id,d.workflow_key,d.started_by,d.input_json,d.created_at,d.updated_at,COALESCE(w.principal,d.started_by),COALESCE(p.contact_id,''),COALESCE(p.matter_id,''),
 EXISTS(SELECT 1 FROM card_intents i WHERE i.workflow_key=d.workflow_key AND NULLIF(i.result_json,'')::jsonb->>'status'='approved'),
 EXISTS(SELECT 1 FROM card_intents i WHERE i.workflow_key=d.workflow_key
 AND COALESCE(NULLIF(i.result_json,'')::jsonb->>'status','') NOT IN ('approved','declined')
 AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id)
 AND EXISTS(SELECT 1 FROM card_tokens t WHERE t.workflow_key=i.workflow_key)),
 COALESCE((SELECT i.provider_module_id FROM card_intents i WHERE i.workflow_key=d.workflow_key),''),
 COALESCE((SELECT c.transaction_id FROM card_confirmed_charges c JOIN card_intents i ON i.workflow_key=c.workflow_key AND i.intent_id=c.intent_id WHERE c.workflow_key=d.workflow_key),''),
 EXISTS(SELECT 1 FROM card_intents i JOIN card_rejections r ON r.intent_id=i.intent_id WHERE i.workflow_key=d.workflow_key AND r.code='admin_no_charge')
 FROM call_drafts d LEFT JOIN retry_workflows w ON w.workflow_key=d.workflow_key LEFT JOIN call_progress p ON p.idempotency_key=d.workflow_key
 WHERE NOT EXISTS(SELECT 1 FROM intake_calls c WHERE c.idempotency_key=d.workflow_key AND c.payment_decline_json='')`

type draftRow struct {
	callDraft
	Holder   string
	Contact  string
	Matter   string
	Approved bool
	Pending  bool
	// Provider is the card processor of the intake's card attempt, if it has one.
	Provider string
	// Confirmed is the LawPay transaction an admin confirmed as this intake's charge.
	Confirmed string
	// Closed is set when an admin closed the last card attempt with no charge.
	Closed bool
}

// unanswered reports a built-in LawPay attempt with no final answer: only an admin
// who checks LawPay can settle it.
func (d draftRow) unanswered() bool { return d.Pending && d.Provider == coreLawPay }

func (d draftRow) cardOutcome() string {
	switch {
	case d.Confirmed != "":
		return outcomeCharged
	case d.Closed:
		return outcomeNoCharge
	}
	return ""
}

type rowScanner interface{ Scan(dest ...any) error }

func scanDraft(row rowScanner) (draftRow, error) {
	var d draftRow
	var raw string
	if err := row.Scan(&d.ID, &d.Key, &d.StartedBy, &raw, &d.Created, &d.Updated, &d.Holder, &d.Contact, &d.Matter, &d.Approved, &d.Pending, &d.Provider, &d.Confirmed, &d.Closed); err != nil {
		return d, err
	}
	return d, json.Unmarshal([]byte(raw), &d.Input)
}

func (d draftRow) card() string {
	switch {
	case d.Approved:
		return "approved"
	case d.Pending:
		return "pending"
	}
	return "none"
}

// draftVisible applies the same record checks as the rest of Intake: an unfinished
// intake is hidden from someone who can't open the contact or matter it names or has
// already made.
func (s *Server) draftVisible(ctx context.Context, labels *staffLabels, d draftRow) (bool, error) {
	for _, id := range []string{d.Input.ContactID, d.Contact} {
		if _, ok, err := labels.contact(ctx, id); err != nil || !ok {
			return false, err
		}
	}
	for _, id := range []string{d.Input.AttachMatterID, d.Matter} {
		if _, ok, err := labels.matter(ctx, id); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// draftDetails is the saved input in the shape POST /api/phone-intake takes, so a
// person or an agent can send it back under the same key.
func draftDetails(in phoneRequest) map[string]any {
	others := in.Others
	if others == nil {
		others = []string{}
	}
	out := map[string]any{
		"idempotency_key": in.IdempotencyKey, "first_name": in.First, "last_name": in.Last, "email": in.Email, "phone": in.Phone,
		"practice_area_id": in.PracticeAreaID, "referral_source": in.Referral, "situation": in.Situation, "emergency": in.Emergency,
		"notes": in.Notes, "others": others, "contact_id": in.ContactID, "new_contact": in.NewContact, "attach_matter_id": in.AttachMatterID,
		"force_matter": in.Force, "format": in.Format, "date": in.Date, "time": in.Time, "attorney_user_id": in.AttorneyUserID, "method": in.Method,
	}
	out["appointment_choice"] = "none"
	if in.Date != "" && in.Time != "" {
		out["appointment_choice"] = "book"
	}
	return out
}

func (s *Server) draftView(ctx context.Context, v viewer, d draftRow, areas, people map[string]string, loc *time.Location) map[string]any {
	holder := strings.TrimPrefix(d.Holder, "user:")
	name := strings.TrimSpace(d.Input.First + " " + d.Input.Last)
	out := map[string]any{
		"id": d.ID, "idempotency_key": d.Key, "name": name, "practice_area_id": d.Input.PracticeAreaID, "practice_area": areas[d.Input.PracticeAreaID],
		"payment_method": d.Input.Method, "payment_label": paymentLabel(d.Input.Method), "started_by_user_id": strings.TrimPrefix(d.StartedBy, "user:"),
		"held_by_user_id": holder, "held_by_name": people[holder], "mine": holder == v.UserID,
		"created_at": d.Created, "updated_at": d.Updated, "date": d.Updated.In(loc).Format("Jan 2, 2006 3:04 PM MST"),
		"card": d.card(), "can_dismiss": v.admin() && !d.Approved && !d.Pending,
		"card_processor": d.Provider, "can_record_card_outcome": v.admin() && d.unanswered(), "card_needs_admin": d.unanswered(), "card_outcome": d.cardOutcome(), "lawpay_transaction_id": d.Confirmed,
		"contact_id": firstNonEmpty(d.Contact, d.Input.ContactID), "matter_id": firstNonEmpty(d.Matter, d.Input.AttachMatterID),
		"url":     Prefix + "/phone-intake?" + url.Values{"context": {v.Token}, "unfinished": {d.ID}}.Encode(),
		"details": draftDetails(d.Input),
	}
	return out
}

// draftLabels reads the names the list shows: practice areas and the firm's people.
// A directory the viewer can't read leaves the names empty; the ids are still given.
func (s *Server) draftLabels(ctx context.Context, v viewer) (map[string]string, map[string]string, error) {
	areaRows, err := s.practiceAreas(ctx, v.Token)
	if err != nil {
		return nil, nil, err
	}
	areas := map[string]string{}
	for _, a := range areaRows {
		areas[a.ID] = a.Name
	}
	people := map[string]string{}
	users, err := listAll[struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}](ctx, s, "/api/v1/user-directory", nil, v.Token)
	if err == nil {
		for _, u := range users {
			people[u.ID] = u.Name
		}
	}
	return areas, people, nil
}

// unfinishedCalls lists the unfinished staff intakes the viewer can see, newest first,
// at most one list page.
func (s *Server) unfinishedCalls(ctx context.Context, v viewer) ([]map[string]any, error) {
	size, err := s.intSetting(ctx, "intake_list_page_size")
	if err != nil {
		return nil, err
	}
	if size < one {
		return nil, unprocessable("Set a positive calls and leads page size in Intake settings.", nil)
	}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT `+draftColumns+` ORDER BY d.updated_at DESC,d.id DESC LIMIT $1`, size)
	if err != nil {
		return nil, err
	}
	var drafts []draftRow
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		drafts = append(drafts, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	if len(drafts) == zero {
		return out, nil
	}
	areas, people, err := s.draftLabels(ctx, v)
	if err != nil {
		return nil, err
	}
	labels := s.staffLabels(v)
	loc := s.location(ctx, v.Token)
	for _, d := range drafts {
		visible, err := s.draftVisible(ctx, labels, d)
		if err != nil {
			return nil, err
		}
		if visible {
			out = append(out, s.draftView(ctx, v, d, areas, people, loc))
		}
	}
	return out, nil
}

// unfinishedCall reads one unfinished intake. One the viewer can't see is not found.
func (s *Server) unfinishedCall(ctx context.Context, v viewer, id string) (draftRow, error) {
	d, err := scanDraft(s.c.DB.QueryRowContext(ctx, `SELECT `+draftColumns+` AND d.id=$1`, id))
	if err == sql.ErrNoRows {
		return d, notFound()
	}
	if err != nil {
		return d, err
	}
	visible, err := s.draftVisible(ctx, s.staffLabels(v), d)
	if err != nil {
		return d, err
	}
	if !visible {
		return d, notFound()
	}
	return d, nil
}

func (s *Server) unfinishedAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	list, err := s.unfinishedCalls(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unfinished": list})
}

func (s *Server) unfinishedDetailAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	d, err := s.unfinishedCall(r.Context(), v, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	areas, people, err := s.draftLabels(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.draftView(r.Context(), v, d, areas, people, s.location(r.Context(), v.Token)))
}

// dismissUnfinishedAPI removes an unfinished intake from the list. Admins only, and
// never while its card is approved or has no final answer: that intake must be
// finished or reviewed, not hidden. Records already made in core stay as they are.
func (s *Server) dismissUnfinishedAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	d, err := s.unfinishedCall(ctx, v, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// The intake's own claim: a dismissal never runs beside a save of the same intake.
	if err := s.claimCall(ctx, d.Key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer func() {
		if err := s.releaseCall(context.WithoutCancel(ctx), d.Key); err != nil {
			s.c.Log.Print("intake: unfinished intake claim release failed")
		}
	}()
	// Read again under the claim: a save may have finished or sent a card meanwhile.
	d, err = s.unfinishedCall(ctx, v, d.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if d.Approved {
		s.fail(w, r, conflictErr("unfinished_card_approved", "The card on this intake was approved, so it can't be dismissed. Choose Finish to save the intake; the card is not charged again.", nil))
		return
	}
	if d.Pending {
		msg := "A card attempt on this intake has no final answer yet, so it can't be dismissed. Ask the staff member who started it to retry it with the same details."
		if d.unanswered() {
			msg = "A card attempt on this intake has no final answer yet, so it can't be dismissed. Check LawPay and record what it shows first."
		}
		s.fail(w, r, conflictErr("unfinished_card_pending", msg, nil))
		return
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM call_drafts WHERE id=$1`, d.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM slot_holds WHERE owner=$1`, d.Key); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO call_draft_dismissals(id,workflow_key,dismissed_by,dismissed_at) VALUES ($1,$2,$3,$4)`, newID(), d.Key, "user:"+v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"id": d.ID, "dismissed": true, "message": "Unfinished intake dismissed."})
}
