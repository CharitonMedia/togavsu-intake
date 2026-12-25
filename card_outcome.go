package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// A built-in LawPay card attempt with no final answer.
//
// Core replays an unanswered LawPay charge only for a request with the same card
// token, and Intake never stores the token. When the person who sent the card cannot
// retry it, nobody can ask LawPay again. An admin then checks LawPay and records what
// it shows:
//
//   - no_charge closes the attempt as a card rejection. Its token is refused from then
//     on, and the intake can be finished with a new card or another payment method, or
//     dismissed.
//   - charged saves the LawPay transaction ID as the attempt's approval. Finishing the
//     intake then records one completed card payment for the original amount with that
//     ID as its reference. No card is sent.
//
// The action runs under the intake's claim and every outcome is audited.

const (
	outcomeNoCharge = "no_charge"
	outcomeCharged  = "charged"
	// adminNoCharge is the card_rejections code of an attempt an admin closed.
	adminNoCharge = "admin_no_charge"
)

// A LawPay transaction ID is printable, has no spaces and is short.
var lawPayTransaction = regexp.MustCompile(`^[!-~]{1,100}$`)

type staffTokenKey struct{}

// withStaffToken carries the signed-in person's token into a continuation that
// otherwise runs as the module, for the one write core takes only from a firm user.
func withStaffToken(ctx context.Context, tok string) context.Context {
	return context.WithValue(ctx, staffTokenKey{}, tok)
}

func staffTokenOf(ctx context.Context) string {
	tok, _ := ctx.Value(staffTokenKey{}).(string)
	return tok
}

type cardAttempt struct {
	Intent      string
	Provider    string
	Amount      int
	Fingerprint string
	Status      string
	Sent        bool
	Rejected    bool
}

// unanswered reports a built-in LawPay attempt that was sent and has no final answer.
func (c cardAttempt) unanswered() bool {
	return c.Provider == coreLawPay && c.Sent && c.Status != "approved" && c.Status != "declined" && !c.Rejected
}

func (s *Server) currentCard(ctx context.Context, key string) (cardAttempt, bool, error) {
	var c cardAttempt
	err := s.c.DB.QueryRowContext(ctx, `SELECT i.intent_id,i.provider_module_id,i.amount_cents,COALESCE(t.token_sha256,''),COALESCE(NULLIF(i.result_json,'')::jsonb->>'status',''),t.workflow_key IS NOT NULL,
 EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id)
 FROM card_intents i LEFT JOIN card_tokens t USING (workflow_key) WHERE i.workflow_key=$1`, key).Scan(&c.Intent, &c.Provider, &c.Amount, &c.Fingerprint, &c.Status, &c.Sent, &c.Rejected)
	if err == sql.ErrNoRows {
		return c, false, nil
	}
	return c, err == nil, err
}

// confirmedCharge answers the LawPay transaction an admin confirmed for this intake.
func (s *Server) confirmedCharge(ctx context.Context, key string) (string, bool, error) {
	var transaction string
	err := s.c.DB.QueryRowContext(ctx, `SELECT c.transaction_id FROM card_confirmed_charges c JOIN card_intents i ON i.workflow_key=c.workflow_key AND i.intent_id=c.intent_id WHERE c.workflow_key=$1`, key).Scan(&transaction)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return transaction, err == nil, err
}

func transactionInUse() error {
	return conflictErr("transaction_in_use", "That LawPay transaction ID is already on another payment. Check the ID in LawPay and enter the one for this charge.", nil)
}

// transactionUnused refuses a transaction ID that another intake holds or that is the
// reference of a payment already in core.
func (s *Server) transactionUnused(ctx context.Context, v viewer, key, transaction string) error {
	var held bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_confirmed_charges WHERE transaction_id=$1 AND workflow_key<>$2
 UNION ALL SELECT 1 FROM card_intents WHERE workflow_key<>$2 AND NULLIF(result_json,'')::jsonb->>'reference_number'=$1)`, transaction, key).Scan(&held); err != nil {
		return err
	}
	if held {
		return transactionInUse()
	}
	payments, err := listAll[corePayment](ctx, s, "/api/v1/payments", nil, v.Token)
	if err != nil {
		return err
	}
	for _, p := range payments {
		if p.Reference == transaction {
			return transactionInUse()
		}
	}
	return nil
}

// recordCardOutcome saves what the admin found in LawPay. The caller holds the
// intake's claim. Sending the same outcome again answers the saved one.
func (s *Server) recordCardOutcome(ctx context.Context, v viewer, key, outcome, transaction string) (map[string]any, error) {
	transaction = strings.TrimSpace(transaction)
	switch outcome {
	case outcomeNoCharge:
		transaction = ""
	case outcomeCharged:
		if !lawPayTransaction.MatchString(transaction) {
			return nil, unprocessable("Enter the LawPay transaction ID of the charge, with no spaces.", nil)
		}
	default:
		return nil, unprocessable("Choose what LawPay shows: no_charge or charged.", nil)
	}
	card, found, err := s.currentCard(ctx, key)
	if err != nil {
		return nil, err
	}
	notPending := conflictErr("card_not_pending", "This intake has no built-in LawPay card attempt waiting for an answer.", nil)
	if !found {
		return nil, notPending
	}
	out := map[string]any{"outcome": outcome, "amount_cents": card.Amount}
	if transaction != "" {
		out["lawpay_transaction_id"] = transaction
	}
	var savedOutcome, savedTransaction string
	err = s.c.DB.QueryRowContext(ctx, `SELECT outcome,transaction_id FROM card_resolutions WHERE intent_id=$1`, card.Intent).Scan(&savedOutcome, &savedTransaction)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err == nil {
		if savedOutcome != outcome || savedTransaction != transaction {
			return nil, conflictErr("card_outcome_recorded", "An admin already recorded a different outcome for this card attempt. Open the intake to see it.", map[string]any{"outcome": savedOutcome})
		}
		out["replayed"] = true
		return out, nil
	}
	if !card.unanswered() {
		return nil, notPending
	}
	if outcome == outcomeCharged {
		if err := s.transactionUnused(ctx, v, key, transaction); err != nil {
			return nil, err
		}
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if outcome == outcomeNoCharge {
		// The same state as a refusal before the processor: the attempt is closed, its
		// token stays unusable, and the next attempt decides its method and fee afresh.
		for _, step := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO card_rejections(intent_id,workflow_key,token_sha256,http_status,code,attempted_at) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (intent_id) DO NOTHING`, []any{card.Intent, key, card.Fingerprint, http.StatusConflict, adminNoCharge, s.now()}},
			{`INSERT INTO card_fee_resets(intent_id,workflow_key) VALUES ($1,$2) ON CONFLICT DO NOTHING`, []any{card.Intent, key}},
			{`DELETE FROM continuation_decisions WHERE workflow_key=$1`, []any{key}},
			{`DELETE FROM continuation_terms WHERE workflow_key=$1`, []any{key}},
			// The admin already knows: no separate rejected-card notice.
			{`INSERT INTO outage_alerts(id,claimed_at) VALUES ('continuation:rejected:' || $1,$2) ON CONFLICT DO NOTHING`, []any{card.Intent, s.now()}},
		} {
			if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
				return nil, err
			}
		}
		if !strings.HasPrefix(key, "public:") {
			// Nothing was written to core for a staff intake whose first card never
			// answered, so the next save may change the payment method and its holder.
			if _, err := tx.ExecContext(ctx, `DELETE FROM retry_workflows WHERE workflow_key=$1 AND NOT EXISTS(SELECT 1 FROM call_progress p WHERE p.idempotency_key=$1)`, key); err != nil {
				return nil, err
			}
		}
	} else {
		res, err := tx.ExecContext(ctx, `INSERT INTO card_confirmed_charges(transaction_id,workflow_key,intent_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, transaction, key, card.Intent)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if n == int64(zero) {
			return nil, transactionInUse()
		}
		raw, err := json.Marshal(modulekit.ProcessorPaymentResult{IntentID: card.Intent, Status: "approved", AmountCents: modulekit.Cents(card.Amount), Destination: "operating", ReferenceNumber: transaction})
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE card_intents SET result_json=$3,updated_at=$4 WHERE workflow_key=$1 AND intent_id=$2`, key, card.Intent, string(raw), s.now()); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO card_resolutions(id,intent_id,workflow_key,outcome,transaction_id,amount_cents,resolved_by,resolved_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, newID(), card.Intent, key, outcome, transaction, card.Amount, "user:"+v.UserID, s.now()); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// recordConfirmedCharge records the payment of a charge an admin confirmed in LawPay:
// one completed card payment on the matter with the transaction ID as its reference.
// A payment with that reference already on the matter is the one made by an earlier
// try, whoever made it, and is returned instead of a second one.
func (s *Server) recordConfirmedCharge(ctx context.Context, tok, key, contactID, matterID string, amount int, transaction string) (string, error) {
	if tok == "" {
		tok = staffTokenOf(ctx)
	}
	if tok == "" {
		return "", conflictErr("payment_recording_pending", "The firm confirmed this card payment and will finish the booking. Do not pay again.", nil)
	}
	review := conflictErr("payment_recording_pending", "A payment with this LawPay transaction ID is on the matter but does not match the card attempt. Review the matter's payments; do not pay again.", nil)
	payments, err := listAll[corePayment](ctx, s, "/api/v1/payments", url.Values{"matter_id": {matterID}}, tok)
	if err != nil {
		return "", err
	}
	for _, p := range payments {
		if p.Reference != transaction {
			continue
		}
		if p.AmountCents != amount || p.Method != "card" || p.Status != "completed" {
			return "", review
		}
		return p.ID, nil
	}
	pay, err := s.createPayment(ctx, tok, key+":pay", map[string]any{"contact_id": contactID, "matter_id": matterID, "amount_cents": amount, "destination": "operating", "method": "card", "source": "intake", "status": "completed", "reference_number": transaction})
	if err != nil {
		return "", err
	}
	if pay.ID == "" || pay.AmountCents != amount || pay.Method != "card" || pay.Status != "completed" {
		return "", review
	}
	return pay.ID, nil
}

func cardOutcomeMessage(out map[string]any) string {
	if str(out, "outcome") == outcomeCharged {
		return "Charge recorded. Finish the intake to save the payment; no card is sent."
	}
	return "Card attempt closed with no charge. Finish the intake with a new card or another payment method."
}

// unfinishedCardOutcomeAPI records the LawPay outcome for an unfinished staff intake.
func (s *Server) unfinishedCardOutcomeAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := r.Context()
	in, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	d, err := s.unfinishedCall(ctx, v, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.claimCall(ctx, d.Key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer func() {
		if err := s.releaseCall(context.WithoutCancel(ctx), d.Key); err != nil {
			s.c.Log.Print("intake: card outcome claim release failed")
		}
	}()
	// Read again under the claim: a save may have finished meanwhile.
	if d, err = s.unfinishedCall(ctx, v, d.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.recordCardOutcome(ctx, v, d.Key, str(in, "outcome"), str(in, "lawpay_transaction_id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out["id"], out["idempotency_key"], out["message"] = d.ID, d.Key, cardOutcomeMessage(out)
	s.done(w, r, http.StatusOK, out)
}

// leadCardOutcomeAPI records the LawPay outcome for a public lead.
func (s *Server) leadCardOutcomeAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := withoutPublicStep(r.Context())
	in, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id := r.PathValue("id")
	_, _, release, err := s.claimAbandoned(ctx, v, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer release()
	out, err := s.recordCardOutcome(ctx, v, "public:"+id, str(in, "outcome"), str(in, "lawpay_transaction_id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out["lead_id"] = id
	out["message"] = "Card attempt closed with no charge. The client can book again with a new card, or staff can take the call."
	if str(out, "outcome") == outcomeCharged {
		out["message"] = "Charge recorded. Choose Finish booking on the lead to save the payment and the booking; no card is sent."
	}
	s.done(w, r, http.StatusOK, out)
}

// leadCard describes a public lead whose built-in LawPay card needs a person: an
// attempt with no final answer, or a charge an admin confirmed that is not yet booked.
type leadCard struct {
	ID        string
	Matter    sql.NullString
	Contact   sql.NullString
	Payload   string
	Updated   time.Time
	Amount    int
	Confirmed string
}

const leadCardColumns = `l.id,l.matter_id,l.contact_id,l.payload_json,l.updated_at,i.amount_cents,COALESCE(c.transaction_id,'')
 FROM leads l JOIN card_intents i ON i.workflow_key='public:' || l.id LEFT JOIN card_confirmed_charges c ON c.workflow_key=i.workflow_key AND c.intent_id=i.intent_id
 WHERE i.provider_module_id='lawpay' AND l.paid=false AND NOT EXISTS(SELECT 1 FROM bookings b WHERE b.lead_id=l.id)
 AND (c.transaction_id IS NOT NULL OR (COALESCE(NULLIF(i.result_json,'')::jsonb->>'status','') NOT IN ('approved','declined')
 AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id)
 AND EXISTS(SELECT 1 FROM card_tokens t WHERE t.workflow_key=i.workflow_key)))`

func scanLeadCard(row rowScanner) (leadCard, error) {
	var c leadCard
	err := row.Scan(&c.ID, &c.Matter, &c.Contact, &c.Payload, &c.Updated, &c.Amount, &c.Confirmed)
	return c, err
}

func (s *Server) leadCardView(v viewer, c leadCard, loc *time.Location) map[string]any {
	var payload map[string]any
	_ = json.Unmarshal([]byte(c.Payload), &payload)
	caller := parsePhone(payload)
	state := "pending"
	if c.Confirmed != "" {
		state = "charge_confirmed"
	}
	return map[string]any{
		"lead_id": c.ID, "name": firstNonEmpty(caller.First+" "+caller.Last, caller.Phone, "Caller details not entered"),
		"matter_id": c.Matter.String, "contact_id": c.Contact.String, "amount_cents": c.Amount, "amount": money(c.Amount),
		"state": state, "lawpay_transaction_id": c.Confirmed, "can_record_card_outcome": v.admin() && state == "pending",
		"appointment_date": str(payload, "date"), "appointment_time": str(payload, "time"),
		"last_activity_at": c.Updated, "date": c.Updated.In(loc).Format("Jan 2, 2006 3:04 PM MST"),
		"url": Prefix + "/lead?" + url.Values{"context": {v.Token}, "lead": {c.ID}}.Encode(),
	}
}

// leadCards lists the public leads whose card needs a person and that the viewer can
// see, oldest first, at most one list page.
func (s *Server) leadCards(ctx context.Context, v viewer) ([]map[string]any, error) {
	size, err := s.intSetting(ctx, "intake_list_page_size")
	if err != nil {
		return nil, err
	}
	if size < one {
		return nil, unprocessable("Set a positive calls and leads page size in Intake settings.", nil)
	}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT `+leadCardColumns+` ORDER BY l.updated_at,l.id LIMIT $1`, size)
	if err != nil {
		return nil, err
	}
	var cards []leadCard
	for rows.Next() {
		c, err := scanLeadCard(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		cards = append(cards, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	if len(cards) == zero {
		return out, nil
	}
	labels := s.staffLabels(v)
	loc := s.location(ctx, v.Token)
	for _, c := range cards {
		if _, ok, err := labels.matter(ctx, c.Matter.String); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		if _, ok, err := labels.contact(ctx, c.Contact.String); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		out = append(out, s.leadCardView(v, c, loc))
	}
	return out, nil
}

// leadCardFor answers the lead's entry in that list, or nil. The caller has already
// checked that the viewer can open the lead.
func (s *Server) leadCardFor(ctx context.Context, v viewer, lead string) (map[string]any, error) {
	c, err := scanLeadCard(s.c.DB.QueryRowContext(ctx, `SELECT `+leadCardColumns+` AND l.id=$1`, lead))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.leadCardView(v, c, s.location(ctx, v.Token)), nil
}

func (s *Server) leadCardsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	list, err := s.leadCards(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lead_cards": list})
}
