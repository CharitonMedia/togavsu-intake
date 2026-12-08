package intake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// coreLawPay is the core's built-in LawPay processor id (Administrative >
// Payments). Card intake through it uses the core's operating fee path, the
// same flow as Unified's staff and public intake charges.
const coreLawPay = "lawpay"

const (
	feeStandard  = "standard_consultation"
	feeEmergency = "emergency_consultation"
)

type hostedConfig struct {
	Processor       string         `json:"processor"`
	PublicKey       string         `json:"public_key"`
	HostedFieldsURL string         `json:"hosted_fields_url"`
	Fees            map[string]int `json:"fees"`
}

// hostedFields reads the core's Hosted Fields configuration. The core serves it
// to a signed-in viewer only; a module service call (the public flow) is refused.
func (s *Server) hostedFields(ctx context.Context, tok string) (hostedConfig, error) {
	var cfg hostedConfig
	if tok == "" {
		return cfg, errors.New("intake: hosted fields need a viewer")
	}
	err := s.call(withoutPublicStep(ctx), http.MethodGet, "/api/v1/payments/hosted-fields", tok, nil, &cfg)
	return cfg, err
}

// cardProcessor picks how a card is charged. Built-in LawPay is used when the
// core selects it and it has keys; otherwise an admin-linked processor module.
func (s *Server) cardProcessor(ctx context.Context, tok string) (string, bool) {
	if tok != "" {
		if cfg, err := s.hostedFields(ctx, tok); err == nil && cfg.Processor == coreLawPay && cfg.PublicKey != "" {
			return coreLawPay, true
		}
	}
	return s.processorLinked(ctx)
}

func lawPayFeeType(emergency bool) string {
	if emergency {
		return feeEmergency
	}
	return feeStandard
}

// lawPayFee is the core's server-authoritative fee for the consult type.
func (s *Server) lawPayFee(ctx context.Context, tok, feeType string) (int, error) {
	cfg, err := s.hostedFields(ctx, tok)
	if err != nil {
		return zero, err
	}
	if cfg.Processor != coreLawPay || cfg.PublicKey == "" {
		return zero, unprocessable("Card payments need a payment processor; check, cash, waived and pro bono are available.", nil)
	}
	fee := cfg.Fees[feeType]
	if fee <= zero {
		return zero, unprocessable("The firm has no consult fee set in Administrative > Payments.", nil)
	}
	return fee, nil
}

// lawPayCharge sends one operating fee charge for this intent through the core.
// The body is rebuilt from durable fields plus the hosted token, never stored,
// so the core replays a lost response for the same token without a new charge.
func (s *Server) lawPayCharge(ctx context.Context, tok, key, intent, token string, amount int) (modulekit.ProcessorPaymentResult, error) {
	result := modulekit.ProcessorPaymentResult{IntentID: intent, AmountCents: modulekit.Cents(amount), Destination: "operating"}
	var feeType, contactID string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT fee_type,COALESCE(contact_id,'') FROM lawpay_charges WHERE intent_id=$1`, intent).Scan(&feeType, &contactID); err != nil {
		return result, err
	}
	body := struct {
		TokenID         string `json:"token_id"`
		FeeType         string `json:"fee_type"`
		ContactID       string `json:"contact_id,omitempty"`
		IntakeReference string `json:"intake_reference"`
	}{token, feeType, contactID, key}
	var out struct {
		OK            bool   `json:"ok"`
		PaymentID     string `json:"payment_id"`
		TransactionID string `json:"lawpay_transaction_id"`
		AmountCents   int    `json:"amount_cents"`
		Status        string `json:"status"`
		Processor     string `json:"processor"`
	}
	err := s.callHdr(withoutPublicStep(ctx), http.MethodPost, "/api/v1/operating/pay", tok, map[string]string{"Idempotency-Key": "intake-lawpay:" + intent}, body, &out)
	var refusal *coreError
	if errors.As(err, &refusal) && refusal.Status == http.StatusUnprocessableEntity && refusal.Code != "validation_failed" {
		// The gateway answered and refused the card. Nothing was charged.
		result.Status, result.DeclineCode = "declined", refusal.Code
		return result, nil
	}
	if errors.As(err, &refusal) && refusal.Code == "post_charge_write_failed" {
		return result, &inputError{Status: http.StatusConflict, Code: "payment_recording_failed", Msg: refusal.Detail}
	}
	if err != nil {
		return result, err
	}
	if !out.OK {
		// The core now selects another processor and charged nothing.
		return result, &coreError{Status: http.StatusConflict, Code: "processor_changed", Detail: "The firm changed its payment processor.", Path: "/api/v1/operating/pay"}
	}
	if out.PaymentID == "" || out.TransactionID == "" || out.AmountCents != amount || out.Status != "completed" {
		return result, errors.New("intake: core LawPay receipt does not match the card attempt")
	}
	raw, err := json.Marshal(map[string]string{"payment_id": out.PaymentID, "status": "completed"})
	if err != nil {
		return result, err
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE card_intents SET recording_json=$2,updated_at=$3 WHERE workflow_key=$1`, key, string(raw), s.now()); err != nil {
		return result, err
	}
	result.Status, result.ReferenceNumber = "approved", out.TransactionID
	return result, nil
}

// bindLawPayCharge fixes the fee type and contact of a new intent before its
// first charge request, so every replay sends the same body.
func (s *Server) bindLawPayCharge(ctx context.Context, key, intent, feeType, contactID string) error {
	_, err := s.c.DB.ExecContext(ctx, `INSERT INTO lawpay_charges(intent_id,workflow_key,fee_type,contact_id,created_at) VALUES ($1,$2,$3,NULLIF($4,''),$5) ON CONFLICT (intent_id) DO NOTHING`, intent, key, feeType, contactID, s.now())
	return err
}

// A core refusal before the gateway is terminal for this intent. Outcome
// unknown, rate limits and server errors stay recovery-only.
func lawPayRefusal(refusal *coreError) bool {
	if refusal.Code == "payment_outcome_unknown" {
		return false
	}
	switch refusal.Status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// recordLawPayCard confirms the core's operating receipt for an approved
// built-in LawPay charge. The core records it; intake only checks it.
func (s *Server) recordLawPayCard(ctx context.Context, tok, key string, amount int) (string, error) {
	var recording, stored string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT recording_json,result_json FROM card_intents WHERE workflow_key=$1`, key).Scan(&recording, &stored); err != nil {
		return "", err
	}
	var rec struct {
		PaymentID string `json:"payment_id"`
	}
	var receipt modulekit.ProcessorPaymentResult
	if recording == "" || stored == "" {
		return "", conflictErr("payment_recording_pending", "The card was approved but has not been recorded. Retry with the same key; do not pay again.", nil)
	}
	if err := json.Unmarshal([]byte(recording), &rec); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(stored), &receipt); err != nil {
		return "", err
	}
	var row struct {
		PaymentID     string `json:"payment_id"`
		TransactionID string `json:"lawpay_transaction_id"`
		AmountCents   int    `json:"amount_cents"`
		Status        string `json:"status"`
		Destination   string `json:"destination"`
	}
	if err := s.call(withoutPublicStep(ctx), http.MethodGet, "/api/v1/operating/payments/"+rec.PaymentID, tok, nil, &row); err != nil {
		return "", err
	}
	if row.PaymentID != rec.PaymentID || row.TransactionID != receipt.ReferenceNumber || row.AmountCents != amount || row.Status != "completed" || row.Destination != "operating" {
		return "", conflictErr("payment_recording_pending", "The card was approved but its payment record needs review. Retry with the same key; do not pay again.", nil)
	}
	return rec.PaymentID, nil
}

func tokenFingerprint(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// insertCall writes the call row and, for a built-in LawPay card, its core
// receipt link in one transaction.
func (s *Server) insertCall(ctx context.Context, operatingPaymentID, query string, args ...any) error {
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return err
	}
	if operatingPaymentID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO operating_receipts(intake_call_id,operating_payment_id) VALUES ($1,$2)`, args[zero], operatingPaymentID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
