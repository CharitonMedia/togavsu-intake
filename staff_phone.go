package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

func paymentLabel(method string) string {
	switch method {
	case "none":
		return "No payment"
	case "waived":
		return "Waived (returning client)"
	case "pro_bono":
		return "Pro bono"
	case "card":
		return "Card"
	case "check":
		return "Check"
	case "cash":
		return "Cash"
	}
	return method
}

func callNote(in phoneRequest) string {
	parts := []string{}
	if in.Situation != "" {
		parts = append(parts, "Situation\n"+in.Situation)
	}
	if in.Notes != "" {
		parts = append(parts, "Call notes\n"+in.Notes)
	}
	if in.Referral != "" {
		parts = append(parts, "Referral source: "+in.Referral)
	}
	if in.Method == "waived" || in.Method == "pro_bono" {
		parts = append(parts, "Consult fee: "+paymentLabel(in.Method))
	}
	return strings.Join(parts, "\n\n")
}
func (s *Server) createStaffMatter(ctx context.Context, tok, key, name, opened string, in phoneRequest) (coreMatter, error) {
	billing, err := s.defaultBillingType(ctx, in.PracticeAreaID)
	if err != nil {
		return coreMatter{}, err
	}
	body := map[string]any{"name": name, "practice_area_id": in.PracticeAreaID, "status": "open", "opened_on": opened, "billing_type": billing}
	if in.Situation != "" {
		body["situation_brief"] = in.Situation
	}
	if in.Method == "pro_bono" {
		body["billing_type"] = "pro_bono"
	}
	// A returning client's consultation waiver is recorded in the call note.
	// It does not waive all future fees on their matter.
	var matter coreMatter
	err = s.callIdem(ctx, http.MethodPost, "/api/v1/matters", tok, key, body, &matter)
	return matter, err
}

// Values use core's billing_type names: hourly or flat.
func (s *Server) defaultBillingType(ctx context.Context, area string) (string, error) {
	st, err := s.settings(ctx)
	if err != nil {
		return "", err
	}
	var choices map[string]string
	if err := json.Unmarshal([]byte(st["default_billing_types_json"]), &choices); err != nil {
		return "", unprocessable("Set default billing types by practice area in Intake settings. Use hourly or flat.", nil)
	}
	for _, value := range choices {
		if value != "hourly" && value != "flat" {
			return "", unprocessable("Set each default billing type to hourly or flat in Intake settings.", nil)
		}
	}
	if value := choices[area]; value != "" {
		return value, nil
	}
	return "hourly", nil
}

func intakeStatusLabel(status string) string {
	switch status {
	case "lead":
		return "Caller details saved"
	case "booking":
		return "Choosing an appointment"
	case stepReview:
		return "Writing their case"
	case stepReviewing:
		return "Waiting for the firm to read"
	case stepDeclined:
		return "Case declined"
	case "processing":
		return "Payment in progress"
	case "booked":
		return "Appointment booked"
	case "paid":
		return "Consultation paid"
	case "Call saved", "Card declined", "Appointment booked":
		return status
	default:
		return "Intake in progress"
	}
}
