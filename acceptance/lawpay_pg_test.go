package acceptance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func (k *kit) builtinLawPay() *coretest.LawPay {
	k.t.Helper()
	k.LawPay.Configure()
	return k.LawPay
}

func TestIntakeBuiltinLawPayPhone(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	fake := k.builtinLawPay()

	methods := k.want(k.do(coretest.Staff, "GET", "/api/payment-methods", "", nil), http.StatusOK)
	if !strings.Contains(methods.Body, `"card":true`) || !strings.Contains(methods.Body, `"processor_module_id":"lawpay"`) || !strings.Contains(methods.Body, `"standard_consultation":15000`) {
		t.Fatalf("built-in LawPay card was not offered: %s", methods.Body)
	}

	t.Run("approved", func(t *testing.T) {
		beforeM, beforeP := k.matters(), k.payments()
		in := phoneIn{key: "synthetic-lawpay-approved", email: k.email("lawpay"), phone: k.phone(), method: "card", token: fakeCardToken(t)}
		paid := k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
		if len(fake.Charges()) != 1 || fake.Charges()[len(fake.Charges())-1].Amount != "15000" || fake.Charges()[len(fake.Charges())-1].AccountID != "synthetic-operating" {
			t.Fatalf("the core fee was not charged once: %+v", fake.Charges())
		}
		if k.matters() != beforeM+1 || k.payments() != beforeP+1 {
			t.Fatal("approved LawPay intake did not write exactly one matter")
		}
		receipt := k.str(paid, "payment_id")
		if receipt == "" || k.moduleCount(`SELECT count(*) FROM intake_calls c JOIN operating_receipts r ON r.intake_call_id=c.id WHERE r.operating_payment_id=$1 AND c.payment_id=r.operating_payment_id`, receipt) != 1 {
			t.Fatalf("the core LawPay receipt was not linked: %s", paid.Body)
		}
		again := k.want(k.postPhone(coretest.Staff, in), http.StatusOK)
		if len(fake.Charges()) != 1 || k.matters() != beforeM+1 || k.str(again, "matter_id") != k.str(paid, "matter_id") || k.str(again, "payment_id") != receipt {
			t.Fatal("a retry charged again or wrote another matter")
		}
	})

	t.Run("declined then fresh card", func(t *testing.T) {
		beforeM := k.matters()
		declined := fakeCardToken(t)
		fake.Decline()
		in := phoneIn{key: "synthetic-lawpay-declined", email: k.email("lawpay-decline"), phone: k.phone(), method: "card", token: declined}
		r := k.want(k.postPhone(coretest.Staff, in), http.StatusPaymentRequired)
		if k.code(r) != "card_declined" || k.matters() != beforeM || len(fake.Charges()) != 2 {
			t.Fatalf("a declined LawPay card wrote a matter: %s", r.Body)
		}
		if k.moduleCount(`SELECT count(*) FROM card_declines WHERE workflow_key=$1`, in.key) != 1 {
			t.Fatal("the decline was not recorded")
		}
		k.want(k.postPhone(coretest.Staff, in), http.StatusPaymentRequired)
		if len(fake.Charges()) != 2 {
			t.Fatal("the same declined token was charged again")
		}
		fake.Approve()
		in.token = fakeCardToken(t)
		k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
		if len(fake.Charges()) != 3 || k.matters() != beforeM+1 {
			t.Fatal("a fresh card after a decline did not finish the intake")
		}
	})

	t.Run("emergency fee", func(t *testing.T) {
		in := phoneIn{key: "synthetic-lawpay-emergency", email: k.email("lawpay-emergency"), phone: k.phone(), method: "card", token: fakeCardToken(t), emergency: true}
		k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
		if fake.Charges()[len(fake.Charges())-1].Amount != "50000" {
			t.Fatalf("the emergency fee was not charged: %+v", fake.Charges()[len(fake.Charges())-1])
		}
	})
}
