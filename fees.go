package intake

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
)

const feeOffMessage = "Consultation fees are off. Turn them on in Admin > Payments."
const feeUnsetMessage = "Set the consultation fee in Admin > Payments."

type consultFees struct {
	Enabled   bool   `json:"enabled"`
	Standard  *int   `json:"standard_cents"`
	Emergency *int   `json:"emergency_cents"`
	Currency  string `json:"currency"`
}

func (s *Server) consultFees(ctx context.Context, tok string) (consultFees, error) {
	var fees consultFees
	err := s.call(ctx, http.MethodGet, "/api/v1/payments/consult-fees", tok, nil, &fees)
	return fees, err
}

func (f consultFees) amount(emergency bool) (int, error) {
	if !f.Enabled {
		return zero, &inputError{Status: http.StatusUnprocessableEntity, Code: "consult_fee_off", Msg: feeOffMessage}
	}
	amount := f.Standard
	if emergency {
		amount = f.Emergency
	}
	if amount == nil || *amount <= zero {
		return zero, &inputError{Status: http.StatusUnprocessableEntity, Code: "consult_fee_unset", Msg: feeUnsetMessage}
	}
	return *amount, nil
}

func money(cents int) string { return fmt.Sprintf("$%d.%02d", cents/hundred, cents%hundred) }

type feeLookup struct {
	s     *Server
	token string
}

func (f feeLookup) feeFor(ctx context.Context, emergency bool) (int, error) {
	fees, err := f.s.consultFees(ctx, f.token)
	if err != nil {
		return zero, err
	}
	return fees.amount(emergency)
}

// A token on an unresolved intent is recovery-only. Declines and verified
// refusals permit a fresh attempt and must confirm the displayed price again.
func (s *Server) cardRecovery(ctx context.Context, key string) (bool, error) {
	var recovery bool
	err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_intents i WHERE workflow_key=$1 AND (NULLIF(result_json,'')::jsonb->>'status'='approved' OR (COALESCE(NULLIF(result_json,'')::jsonb->>'status','')<>'declined' AND NOT EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id) AND EXISTS(SELECT 1 FROM card_tokens t WHERE t.workflow_key=i.workflow_key))))`, key).Scan(&recovery)
	return recovery, err
}

func missingQuote(field string) error {
	return &inputError{Status: http.StatusBadRequest, Code: "validation", Msg: "Send the consultation amount you reviewed in " + field + "."}
}

func (s *Server) checkCardQuote(ctx context.Context, tok, key string, emergency bool, quoted int, saved *int) error {
	recovery, err := s.cardRecovery(ctx, key)
	if err != nil || recovery {
		return err
	}
	fees, err := s.consultFees(ctx, tok)
	if err != nil {
		return err
	}
	current := fees.Standard
	if emergency {
		current = fees.Emergency
	}
	if fees.Enabled && current == nil {
		_, err = fees.amount(emergency)
		return err
	}
	if fees.Enabled && current != nil && quoted == *current && (saved == nil || quoted == *saved) {
		return nil
	}
	// Reset only decisions that can no longer cause a charge. Keep the old
	// intent as refusal evidence so authorizeCard rotates its core key.
	refusal := &coreError{Status: http.StatusConflict, Code: "consult_fee_changed", Details: map[string]any{"amount_cents": current, "enabled": fees.Enabled}}
	if saved == nil {
		return refusal
	}
	var intent, fingerprint string
	err = s.c.DB.QueryRowContext(ctx, `SELECT i.intent_id,COALESCE(t.token_sha256,'') FROM card_intents i LEFT JOIN card_tokens t USING(workflow_key) WHERE workflow_key=$1`, key).Scan(&intent, &fingerprint)
	if err == nil {
		return s.rejectFeeIntent(ctx, key, intent, fingerprint, refusal)
	}
	if err != sql.ErrNoRows {
		return err
	}
	for _, table := range []string{"continuation_decisions", "continuation_terms"} {
		if _, err := s.c.DB.ExecContext(ctx, `DELETE FROM `+table+` WHERE workflow_key=$1`, key); err != nil {
			return err
		}
	}
	return refusal
}
