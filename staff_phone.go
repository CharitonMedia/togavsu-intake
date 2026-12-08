package intake

import (
	"context"
	"net/http"
	"strings"
)

// feeFor is the staff intake pricing boundary. Until core exposes consult fees
// independently of cards, check/cash and linked processors use the module setting.
// Built-in LawPay must display and charge the core's authoritative amount.
type feeLookup struct {
	s                      *Server
	token, area, processor string
}

func (f feeLookup) feeFor(ctx context.Context, emergency bool) (int, error) {
	if f.processor == coreLawPay {
		return f.s.lawPayFee(ctx, f.token, lawPayFeeType(emergency))
	}
	return f.s.consultFee(ctx, f.area)
}

func paymentLabel(method string) string {
	switch method {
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
	body := map[string]any{"name": name, "practice_area_id": in.PracticeAreaID, "status": "open", "opened_on": opened, "billing_type": "hourly"}
	if in.Situation != "" {
		body["situation_brief"] = in.Situation
	}
	if in.Method == "pro_bono" {
		body["billing_type"] = "pro_bono"
	}
	// A returning client's consultation waiver is recorded in the call note.
	// It does not waive all future fees on their matter.
	var matter coreMatter
	err := s.callIdem(ctx, http.MethodPost, "/api/v1/matters", tok, key, body, &matter)
	return matter, err
}
