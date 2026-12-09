package intake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Financial identity survives module restarts. No hosted token is persisted.
// The core owns authorization/recovery; Intake owns its approved continuation.
func cardDigest(in phoneRequest) (string, error) {
	return legacyCardDigest(withoutBooking(in))
}

// Retained only to recognize an unchanged historical request before upgrading
// its digest. New financial identities never bind booking choices.
func legacyCardDigest(in phoneRequest) (string, error) {
	in.PaymentToken = ""
	in.AmountSet = false
	raw, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// chargeTerms carries what a built-in LawPay charge sends besides the token.
type chargeTerms struct {
	FeeType   string
	ContactID string
}

func (s *Server) authorizeCard(ctx context.Context, tok, key, provider, digest, token string, amount int, terms chargeTerms, legacyDigests ...string) (result modulekit.ProcessorPaymentResult, resultErr error) {
	if amount <= zero {
		return result, unprocessable("Set the consultation fee in Admin > Payments.", nil)
	}
	fingerprint := ""
	if token != "" {
		sum := sha256.Sum256([]byte(token))
		fingerprint = hex.EncodeToString(sum[:])
	}
	res, err := s.c.DB.ExecContext(ctx, `INSERT INTO card_intents(workflow_key,intent_id,provider_module_id,request_sha256,amount_cents,created_at,updated_at)
 VALUES ($1,$2,$3,$4,$5,$6,$6) ON CONFLICT (workflow_key) DO NOTHING`, key, newID(), provider, digest, amount, s.now())
	if err != nil {
		return result, err
	}
	fresh, err := res.RowsAffected()
	if err != nil {
		return result, err
	}
	var intent, originalProvider, originalDigest, originalFingerprint, stored string
	var originalAmount int
	if err := s.c.DB.QueryRowContext(ctx, `SELECT i.intent_id,i.provider_module_id,i.request_sha256,i.amount_cents,COALESCE(t.token_sha256,''),i.result_json FROM card_intents i LEFT JOIN card_tokens t USING (workflow_key) WHERE i.workflow_key=$1`, key).Scan(&intent, &originalProvider, &originalDigest, &originalAmount, &originalFingerprint, &stored); err != nil {
		return result, err
	}
	// These refusals happen before the processor. No financial outcome needs
	// recovery, so a new attempt may use the current fee and a fresh core key.
	var feeRefused bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_rejections WHERE intent_id=$1 AND code IN ('consult_fee_off','consult_fee_unset','consult_fee_changed') UNION ALL SELECT 1 FROM card_fee_resets WHERE intent_id=$1)`, intent).Scan(&feeRefused); err != nil {
		return result, err
	}
	if feeRefused {
		// An unsent token can be retried, but older processor-used tokens
		// remain unusable after this price reset.
		var used bool
		if fingerprint != "" {
			if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_declines WHERE workflow_key=$1 AND token_sha256=$2 UNION ALL SELECT 1 FROM card_rejections WHERE workflow_key=$1 AND token_sha256=$2 AND code NOT IN ('consult_fee_off','consult_fee_unset','consult_fee_changed'))`, key, fingerprint).Scan(&used); err != nil {
				return result, err
			}
		}
		if used {
			// This attempt sent nothing either. Do not let its newly read
			// price become a recovery price for the next valid card.
			if _, err := s.c.DB.ExecContext(ctx, `WITH old_terms AS (DELETE FROM continuation_terms WHERE workflow_key=$1) DELETE FROM continuation_decisions WHERE workflow_key=$1`, key); err != nil {
				return result, err
			}
			return result, cardRejected()
		}
		if strings.HasPrefix(key, "public:") {
			if _, err := s.c.DB.ExecContext(ctx, `DELETE FROM approval_resolutions WHERE lead_id=$1`, strings.TrimPrefix(key, "public:")); err != nil {
				return result, err
			}
		}
		intent = newID()
		if _, err := s.c.DB.ExecContext(ctx, `UPDATE card_intents SET intent_id=$2,provider_module_id=$3,request_sha256=$4,amount_cents=$5,result_json='',recording_json='',updated_at=$6 WHERE workflow_key=$1`, key, intent, provider, digest, amount, s.now()); err != nil {
			return result, err
		}
		originalProvider, originalDigest, originalAmount = provider, digest, amount
		originalFingerprint, stored, fresh = "", "", int64(one)
	}
	digestMatches := originalDigest == digest
	// Historical card identities may include booking fields.
	// Upgrade a matching legacy identity once, so later rebooking can change slots.
	if !digestMatches {
		for _, legacy := range legacyDigests {
			if originalDigest == legacy {
				digestMatches = true
				break
			}
		}
	}
	if originalProvider != provider || !digestMatches || originalAmount != amount {
		return result, conflictErr("idempotency_conflict", "This card attempt has different intake details. Recover the original attempt with the same key.", nil)
	}
	if originalDigest != digest {
		if _, err := s.c.DB.ExecContext(ctx, `UPDATE card_intents SET request_sha256=$2 WHERE workflow_key=$1`, key, digest); err != nil {
			return result, err
		}
	}
	if stored != "" {
		if err := json.Unmarshal([]byte(stored), &result); err != nil {
			return result, err
		}
	}
	// Only a decline of this exact current intent can be reused locally. Token
	// history is evidence against authorizing it again, never a receipt to replay.
	currentDecline := result.IntentID == intent && result.Status == "declined"
	var rejected bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_rejections WHERE intent_id=$1)`, intent).Scan(&rejected); err != nil {
		return result, err
	}
	if rejected {
		if err := s.alertCardRejection(withoutPublicStep(context.WithoutCancel(ctx)), key, intent); err != nil {
			s.c.Log.Print("intake: rejected card notification failed; retry will try again")
		}
	}
	if rejected && (token == "" || fingerprint == originalFingerprint) {
		return result, cardRejected()
	}
	if currentDecline && (token == "" || fingerprint == originalFingerprint) {
		return result, nil
	}
	knownToken := false
	if fingerprint != "" {
		if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_declines WHERE workflow_key=$1 AND token_sha256=$2 UNION ALL SELECT 1 FROM card_rejections WHERE workflow_key=$1 AND token_sha256=$2)`, key, fingerprint).Scan(&knownToken); err != nil {
			return result, err
		}
	}
	defer func() {
		if resultErr != nil && !rejected && originalFingerprint != "" && result.Status != "approved" && result.Status != "declined" {
			if err := s.alertCardContinuation(withoutPublicStep(context.WithoutCancel(ctx)), key, "Card payment pending; intake is incomplete; staff review needed"); err != nil {
				s.c.Log.Print("intake: pending continuation notification failed; outage watch will retry")
			}
		}
	}()
	if provider != coreLawPay {
		ctx = withoutPublicStep(ctx)
	}
	path := "/api/v1/modules/contracts/" + modulekit.ProcessorPaymentContract + "/"
	hdr := map[string]string{"X-Togavsu-Contract-Provider": provider}
	authorize := fresh != int64(zero)
	if rejected {
		// A core refusal never reached the provider. Only a fresh token may
		// start a new intent; previously used tokens remain unusable.
		if knownToken {
			return result, cardRejected()
		}
		authorize = true
	}
	if !authorize {
		// Recover even when the submitted token belongs to an earlier decline.
		// Clear the local result so a missing/failed recovery cannot reuse it.
		prior := result
		priorStatus := prior.Status
		result = modulekit.ProcessorPaymentResult{}
		if provider == coreLawPay {
			// The core keeps one stored answer per intent request. A confirmed
			// result is final; an unknown one replays only with the same token.
			switch {
			case priorStatus == "approved" || currentDecline:
				result, err = prior, nil
			case token != "" && fingerprint == originalFingerprint:
				result, err = s.lawPayCharge(ctx, tok, key, intent, token, amount)
				if feeRefusal(err) {
					rejected = true
					return result, err
				}
				var refusal *coreError
				if errors.As(err, &refusal) && lawPayRefusal(refusal) {
					err = &coreError{Status: http.StatusNotFound, Code: "not_found", Path: "lawpay"}
				}
			default:
				err = &coreError{Status: http.StatusNotFound, Code: "not_found", Path: "lawpay"}
			}
		} else {
			err = s.callHdr(ctx, http.MethodPost, path+"recover", tok, hdr, map[string]string{"intent_id": intent}, &result)
		}
		if isStatus(err, http.StatusNotFound) && currentDecline {
			// Missing recovery cannot erase a confirmed terminal receipt.
			result, err = prior, nil
			authorize = token != "" && fingerprint != originalFingerprint && !knownToken
		} else if isStatus(err, http.StatusNotFound) {
			if originalFingerprint != "" || priorStatus != "" {
				if priorStatus != "approved" {
					if _, err := s.c.DB.ExecContext(ctx, `UPDATE card_intents SET result_json='',updated_at=$2 WHERE workflow_key=$1`, key, s.now()); err != nil {
						return result, err
					}
				}
				return result, cardPaymentPending()
			}
			authorize = true // An empty intent that has never sent a token.
		} else if err != nil {
			return result, err
		} else {
			if err := validCardReceipt(result, intent, amount); err != nil {
				return result, err
			}
			// Only an unused token can start another intent after a confirmed
			// decline. All previously bound tokens stay recovery-only.
			authorize = result.Status == "declined" && token != "" && fingerprint != originalFingerprint && !knownToken
		}
	}
	if authorize {
		if token == "" {
			return result, unprocessable("Enter card details through the payment processor before trying a new card.", nil)
		}
		// This branch starts an unsent intent. Recovery above must never reprice.
		var priceRefusal error
		if terms.FeeType != "" {
			fees, feeErr := s.consultFees(ctx, tok)
			if feeErr != nil {
				return result, feeErr
			}
			current, feeErr := fees.amount(terms.FeeType == feeEmergency)
			if feeErr != nil || current != amount {
				status := http.StatusConflict
				code, message := "consult_fee_changed", "The consultation fee has changed. Review the current fee, then try again."
				if feeErr != nil {
					var body map[string]any
					status, body = statusOf(feeErr)
					code, message = str(body, "code"), feeErr.Error()
				}
				currentAmount := fees.Standard
				if terms.FeeType == feeEmergency {
					currentAmount = fees.Emergency
				}
				priceRefusal = &coreError{Status: status, Code: code, Detail: message, Details: map[string]any{"amount_cents": currentAmount, "enabled": fees.Enabled}}
			}
		}

		tx, txErr := s.c.DB.BeginTx(ctx, nil)
		if txErr != nil {
			return result, txErr
		}
		defer tx.Rollback()
		if result.Status == "declined" || rejected {
			// Recovery may be our first sight of this decline. Preserve the old
			// token before rotation so it can never authorize another intent.
			raw, err := json.Marshal(result)
			if err != nil {
				return result, err
			}
			if !rejected {
				if _, err := tx.ExecContext(ctx, `INSERT INTO card_declines(intent_id,workflow_key,token_sha256,result_json,attempted_at) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (intent_id) DO NOTHING`, intent, key, originalFingerprint, string(raw), s.now()); err != nil {
					return result, err
				}
			}
			if strings.HasPrefix(key, "public:") {
				if _, err := tx.ExecContext(ctx, `DELETE FROM approval_resolutions WHERE lead_id=$1`, strings.TrimPrefix(key, "public:")); err != nil {
					return result, err
				}
			}
			intent = newID()
			if _, err := tx.ExecContext(ctx, `UPDATE card_intents SET intent_id=$2,result_json='',updated_at=$3 WHERE workflow_key=$1`, key, intent, s.now()); err != nil {
				return result, err
			}
			// The decline remains in card_declines. The call row describes the
			// current workflow outcome, which is no longer a confirmed decline.
			if _, err := tx.ExecContext(ctx, `DELETE FROM intake_calls WHERE idempotency_key=$1 AND matter_id IS NULL AND payment_decline_json<>''`, key); err != nil {
				return result, err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO card_tokens(workflow_key,token_sha256) VALUES ($1,$2) ON CONFLICT (workflow_key) DO UPDATE SET token_sha256=EXCLUDED.token_sha256`, key, fingerprint); err != nil {
			return result, err
		}
		if err := tx.Commit(); err != nil {
			return result, err
		}
		rejected = false
		originalFingerprint = fingerprint
		result = modulekit.ProcessorPaymentResult{}
		if priceRefusal != nil {
			rejected = true
			return result, s.rejectFeeIntent(ctx, key, intent, fingerprint, priceRefusal)
		}
		if provider == coreLawPay {
			if err := s.bindLawPayCharge(ctx, key, intent, terms.FeeType, terms.ContactID); err != nil {
				return result, err
			}
			result, err = s.lawPayCharge(ctx, tok, key, intent, token, amount)
		} else {
			err = s.callHdr(ctx, http.MethodPost, path+"authorize", tok, hdr, modulekit.ProcessorPaymentWrite{IntentID: intent, AmountCents: modulekit.Cents(amount), Destination: "operating", PaymentToken: token}, &result)
		}
		if feeRefusal(err) {
			rejected = true
			if provider == coreLawPay {
				return result, err
			}
			return result, s.rejectFeeIntent(ctx, key, intent, fingerprint, err)
		}
		var refusal *coreError
		if errors.As(err, &refusal) && (terminalCardRefusal(refusal) || provider == coreLawPay && lawPayRefusal(refusal)) {
			// Only verified pre-provider refusals are terminal. Persist only
			// their status/code, never their detail or a processor receipt.
			if _, saveErr := s.c.DB.ExecContext(ctx, `INSERT INTO card_rejections(intent_id,workflow_key,token_sha256,http_status,code,attempted_at) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (intent_id) DO NOTHING`, intent, key, fingerprint, refusal.Status, refusal.Code, s.now()); saveErr != nil {
				return result, saveErr
			}
			rejected = true
			if alertErr := s.alertCardRejection(context.WithoutCancel(ctx), key, intent); alertErr != nil {
				s.c.Log.Print("intake: rejected card notification failed; retry will try again")
			}
			return result, cardRejected()
		}
		if errors.As(err, &refusal) && refusal.Status >= http.StatusBadRequest && refusal.Status < http.StatusInternalServerError {
			return result, cardPaymentPending()
		}
	}
	if err != nil {
		return result, err
	}
	// The core validates the provider result; still require the receipt bound to
	// this continuation before interpreting its status.
	if err := validCardReceipt(result, intent, amount); err != nil {
		return result, err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE card_intents SET result_json=$2,updated_at=$3 WHERE workflow_key=$1`, key, string(raw), s.now()); err != nil {
		return result, err
	}
	if result.Status == "declined" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO card_declines(intent_id,workflow_key,token_sha256,result_json,attempted_at) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (intent_id) DO NOTHING`, intent, key, originalFingerprint, string(raw), s.now()); err != nil {
			return result, err
		}
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	switch result.Status {
	case "approved":
		if result.ReferenceNumber == "" {
			return result, errors.New("intake: processor approval has no reference")
		}
		return result, nil
	case "declined":
		return result, nil
	default:
		return result, cardPaymentPending()
	}
}

// Verified against core 328713d53421: contracts_http.go, processor_contract.go
// and contracts.go emit these codes before sending the provider request.
// Provider transport failures and invalid results use conflict; oversized
// responses use too_large. Those and unknown codes must remain recovery-only.
func terminalCardRefusal(refusal *coreError) bool {
	if refusal.Status < http.StatusBadRequest || refusal.Status >= http.StatusInternalServerError {
		return false
	}
	switch refusal.Code {
	case "validation", "scope_denied", "forbidden", "contract_unlinked", "not_found", "payload_too_large":
		return true
	case "idempotency_conflict":
		// Intake never sends a second authorize for an intent after binding a
		// token. It recovers instead, even on not_found. Only an empty intent
		// with no token ever sent may authorize after recover finds no record;
		// confirmed declines/rejections rotate to a NEW intent first. Thus this
		// conflict cannot follow an earlier provider request by this workflow.
		return true
	default:
		return false
	}
}

func cardPaymentPending() error {
	return conflictErr("payment_pending", "The processor is confirming this card attempt. Retry with the same key; do not pay again.", nil)
}

func validCardReceipt(result modulekit.ProcessorPaymentResult, intent string, amount int) error {
	if result.IntentID != intent || result.AmountCents != modulekit.Cents(amount) || result.Destination != "operating" {
		return errors.New("intake: processor receipt does not match the card attempt")
	}
	return nil
}

// An approved pre-matter receipt is not a payment-write grant. Ask the real
// core to deliver its scoped recording grant to the selected processor.
func (s *Server) recordApprovedCard(ctx context.Context, tok, key, provider, contactID, matterID string, amount int) (string, error) {
	var init struct {
		PaymentID string `json:"payment_id"`
		Status    string `json:"status"`
	}
	var recording string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT recording_json FROM card_intents WHERE workflow_key=$1`, key).Scan(&recording); err != nil {
		return "", err
	}
	if recording != "" {
		if err := json.Unmarshal([]byte(recording), &init); err != nil {
			return "", err
		}
	} else {
		if err := s.callIdem(ctx, http.MethodPost, "/api/v1/payments/processor-initializations", tok, key+":processor-recording", map[string]any{
			"processor_module_id": provider, "contact_id": contactID, "matter_id": matterID, "amount_cents": amount, "destination": "operating",
		}, &init); err != nil {
			return "", err
		}
		if init.Status != "authorized" || init.PaymentID == "" {
			return "", conflictErr("payment_recording_pending", "The card was approved but has not been recorded. Retry with the same key; do not pay again.", nil)
		}
		raw, err := json.Marshal(init)
		if err != nil {
			return "", err
		}
		if _, err := s.c.DB.ExecContext(ctx, `UPDATE card_intents SET recording_json=$2,updated_at=$3 WHERE workflow_key=$1`, key, string(raw), s.now()); err != nil {
			return "", err
		}
	}
	interval, err := s.intSetting(ctx, "payment_record_poll_seconds")
	if err != nil {
		return "", err
	}
	if interval < one {
		return "", unprocessable("Set a positive payment recording poll interval in Intake settings.", nil)
	}
	for {
		var payment corePayment
		err := s.call(ctx, http.MethodGet, "/api/v1/payments/"+init.PaymentID, tok, nil, &payment)
		if err == nil {
			if payment.ID != init.PaymentID || payment.AmountCents != amount || payment.Method != "card" || payment.Status != "completed" {
				return "", conflictErr("payment_recording_pending", "The card was approved but its payment record needs review. Retry with the same key; do not pay again.", nil)
			}
			return payment.ID, nil
		}
		if !isStatus(err, http.StatusNotFound) {
			return "", err
		}
		timer := time.NewTimer(durationSeconds(interval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}

// Core 2g binds this consumer's stored approval to its new target atomically.
// No viewer, hosted token or caller-supplied money fields enter this operation.
func (s *Server) recordPublicCard(ctx context.Context, key, contactID, matterID string, amount int) (string, error) {
	var intent string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT intent_id FROM card_intents WHERE workflow_key=$1`, key).Scan(&intent); err != nil {
		return "", err
	}
	var payment corePayment
	if err := s.call(withoutPublicStep(ctx), http.MethodPost, "/api/v1/modules/contracts/"+modulekit.ProcessorPaymentContract+"/record", "", modulekit.ProcessorPaymentRecord{IntentID: intent, ContactID: modulekit.ID(contactID), MatterID: modulekit.ID(matterID)}, &payment); err != nil {
		return "", err
	}
	if payment.ID == "" || payment.AmountCents != amount || payment.Method != "card" || payment.Status != "completed" {
		return "", errors.New("intake: recorded payment does not match the approved card")
	}
	return payment.ID, nil
}

func cardRejected() error {
	return &inputError{Status: http.StatusPaymentRequired, Code: "card_rejected", Msg: "The card could not be processed. Please try a fresh card or contact the firm."}
}

// Called before acquiring a staff slot hold. The caller still uses authorizeCard
// to validate the request identity and return its terminal result.
func (s *Server) sameTerminalCard(ctx context.Context, key, token string) (bool, error) {
	fingerprint := ""
	if token != "" {
		sum := sha256.Sum256([]byte(token))
		fingerprint = hex.EncodeToString(sum[:])
	}
	var terminal bool
	err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM card_intents i JOIN card_tokens t USING (workflow_key)
 WHERE i.workflow_key=$1 AND ($2 OR t.token_sha256=$3) AND
 ((NULLIF(i.result_json,'')::jsonb->>'status'='declined' AND NULLIF(i.result_json,'')::jsonb->>'intent_id'=i.intent_id)
 OR EXISTS(SELECT 1 FROM card_rejections r WHERE r.intent_id=i.intent_id)))`, key, token == "", fingerprint).Scan(&terminal)
	return terminal, err
}

// Forget only the unsent price decision, preserving the rejected intent as
// evidence. Callers hold the workflow claim across authorization and recovery.
func (s *Server) rejectFeeIntent(ctx context.Context, key, intent, fingerprint string, refusalErr error) error {
	var refusal *coreError
	if !errors.As(refusalErr, &refusal) {
		return refusalErr
	}
	ctx = context.WithoutCancel(ctx)
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO card_rejections(intent_id,workflow_key,token_sha256,http_status,code,attempted_at) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (intent_id) DO NOTHING`, intent, key, fingerprint, refusal.Status, refusal.Code, s.now()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO card_fee_resets(intent_id,workflow_key) VALUES($1,$2) ON CONFLICT DO NOTHING`, intent, key); err != nil {
		return err
	}
	for _, table := range []string{"continuation_decisions", "continuation_terms"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE workflow_key=$1`, key); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return refusalErr
}
