package intake

import (
	"net/http"
	"testing"
)

func TestCoreConsultFeeMessages(t *testing.T) {
	for _, tc := range []struct{ code, message string }{{"consult_fee_off", feeOffMessage}, {"consult_fee_unset", feeUnsetMessage}} {
		status, body := statusOf(&coreError{Status: http.StatusUnprocessableEntity, Code: tc.code, Detail: "processor-specific text"})
		if status != http.StatusUnprocessableEntity || body["message"] != tc.message || body["code"] != tc.code {
			t.Fatal(status, body)
		}
	}
}
