package acceptance

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// fakeLawPay is a local TLS stand-in for the LawPay API that the core's built-in
// processor calls. The core requires an https address; the test trusts only this
// server's certificate. No outside host is reached.
type fakeLawPay struct {
	mu      sync.Mutex
	charges []map[string]string
	decline map[string]bool // hosted tokens to decline
}

func (f *fakeLawPay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/charges" {
		http.NotFound(w, r)
		return
	}
	var in map[string]string
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.charges = append(f.charges, in)
	n := len(f.charges)
	status := "COMPLETED"
	if f.decline[in["method"]] {
		status = "DECLINED"
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "synthetic-lawpay-txn-" + pad7(n), "status": status, "amount": in["amount"], "account_id": in["account_id"]})
}

func (f *fakeLawPay) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.charges)
}

func (f *fakeLawPay) last() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.charges[len(f.charges)-1]
}

// builtinLawPay configures the core's built-in LawPay against the local stand-in.
func (k *kit) builtinLawPay() *fakeLawPay {
	k.t.Helper()
	fake := &fakeLawPay{decline: map[string]bool{}}
	srv := httptest.NewTLSServer(fake)
	k.t.Cleanup(srv.Close)
	transport := http.DefaultTransport.(*http.Transport)
	saved := transport.TLSClientConfig
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	k.t.Cleanup(func() { transport.TLSClientConfig = saved })
	for key, v := range map[string]string{
		"lawpay.api_url": srv.URL, "lawpay.secret_key": "synthetic-secret-" + fakeCardToken(k.t),
		"lawpay.public_key": "synthetic-public-" + fakeCardToken(k.t), "lawpay.operating_account": "synthetic-operating",
	} {
		k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": v})
	}
	return fake
}

func TestIntakeBuiltinLawPayPhone(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	fake := k.builtinLawPay()

	methods := k.want(k.do(coretest.Staff, "GET", "/api/payment-methods", "", nil), http.StatusOK)
	if !strings.Contains(methods.Body, `"card":true`) || !strings.Contains(methods.Body, `"processor_module_id":"lawpay"`) || !strings.Contains(methods.Body, `"standard_consultation":17500`) {
		t.Fatalf("built-in LawPay card was not offered: %s", methods.Body)
	}

	t.Run("approved", func(t *testing.T) {
		beforeM, beforeP := k.matters(), k.payments()
		in := phoneIn{key: "synthetic-lawpay-approved", email: k.email("lawpay"), phone: k.phone(), method: "card", token: fakeCardToken(t)}
		paid := k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
		if fake.count() != 1 || fake.last()["amount"] != "17500" || fake.last()["account_id"] != "synthetic-operating" {
			t.Fatalf("the core fee was not charged once: %+v", fake.charges)
		}
		if k.matters() != beforeM+1 || k.payments() != beforeP {
			t.Fatal("approved LawPay intake did not write exactly one matter")
		}
		receipt := k.str(paid, "payment_id")
		if receipt == "" || k.moduleCount(`SELECT count(*) FROM intake_calls c JOIN operating_receipts r ON r.intake_call_id=c.id WHERE r.operating_payment_id=$1 AND c.payment_id IS NULL`, receipt) != 1 {
			t.Fatalf("the core LawPay receipt was not linked: %s", paid.Body)
		}
		again := k.want(k.postPhone(coretest.Staff, in), http.StatusOK)
		if fake.count() != 1 || k.matters() != beforeM+1 || k.str(again, "matter_id") != k.str(paid, "matter_id") || k.str(again, "payment_id") != receipt {
			t.Fatal("a retry charged again or wrote another matter")
		}
	})

	t.Run("declined then fresh card", func(t *testing.T) {
		beforeM := k.matters()
		declined := fakeCardToken(t)
		fake.mu.Lock()
		fake.decline[declined] = true
		fake.mu.Unlock()
		in := phoneIn{key: "synthetic-lawpay-declined", email: k.email("lawpay-decline"), phone: k.phone(), method: "card", token: declined}
		r := k.want(k.postPhone(coretest.Staff, in), http.StatusPaymentRequired)
		if k.code(r) != "card_declined" || k.matters() != beforeM || fake.count() != 2 {
			t.Fatalf("a declined LawPay card wrote a matter: %s", r.Body)
		}
		if k.moduleCount(`SELECT count(*) FROM card_declines WHERE workflow_key=$1`, in.key) != 1 {
			t.Fatal("the decline was not recorded")
		}
		k.want(k.postPhone(coretest.Staff, in), http.StatusPaymentRequired)
		if fake.count() != 2 {
			t.Fatal("the same declined token was charged again")
		}
		in.token = fakeCardToken(t)
		k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
		if fake.count() != 3 || k.matters() != beforeM+1 {
			t.Fatal("a fresh card after a decline did not finish the intake")
		}
	})

	t.Run("emergency fee", func(t *testing.T) {
		in := phoneIn{key: "synthetic-lawpay-emergency", email: k.email("lawpay-emergency"), phone: k.phone(), method: "card", token: fakeCardToken(t), emergency: true}
		k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
		if fake.last()["amount"] != "50000" {
			t.Fatalf("the emergency fee was not charged: %+v", fake.last())
		}
	})
}
