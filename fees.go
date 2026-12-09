package intake

import (
	"context"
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
