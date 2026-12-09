package acceptance

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	intake "github.com/CharitonMedia/togavsu-intake"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// MOD-ITK-07: the public flow records the lead before payment, refuses a changed amount,
// rechecks the slot, and stores consent with version, IP and user agent.
func TestMODITK07PublicFlow(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.setSetting("terms_version", "2026.1")
	ua := "SyntheticPublic/2026"
	email, phone := k.email("lead"), k.phone()

	p := k.public(ua)
	p.start()
	lead := k.wantOne(p.lead(email, phone, "Avery", "Sample"), http.StatusOK, http.StatusCreated)
	leadID := k.str(lead, "lead_id")
	consent := k.moduleString(`SELECT consent_version || '|' || consent_ip || '|' || consent_user_agent FROM leads WHERE id = $1`, leadID)
	parts := strings.Split(consent, "|")
	if len(parts) != 3 || parts[0] != "2026.1" || parts[1] == "" || parts[2] != ua {
		t.Fatalf("consent: %s", consent)
	}
	mattersBeforePay := k.matters()
	paysBefore := k.payments()
	if k.moduleCount(`SELECT count(*) FROM leads WHERE id = $1`, leadID) != 1 {
		t.Fatal("the lead was not recorded before payment")
	}

	k.publicBook(p, leadID)
	wrong := p.do(http.MethodPost, "/p/intake/api/public/pay", map[string]any{
		"step_token": p.tok, "lead_id": leadID, "method": "check", "amount_cents": 1,
	})
	if wrong.Code < 400 || !strings.Contains(wrong.Body, "The consultation fee has changed. Reload this page to see the current fee, then try again.") {
		t.Fatalf("changed amount: %d %s", wrong.Code, wrong.Body)
	}
	if k.matters() != mattersBeforePay || k.payments() != paysBefore {
		t.Fatalf("a refused amount wrote a matter or a payment")
	}

	t.Run("slot taken before payment", func(t *testing.T) {
		p := k.public(ua)
		p.start()
		lead := k.wantOne(p.lead(k.email("slot"), k.phone(), "Avery", "Sample"), http.StatusOK, http.StatusCreated)
		leadID := k.str(lead, "lead_id")
		start := k.publicBook(p, leadID)
		end := mustTime(start).Add(time.Hour).UTC().Format(time.RFC3339)
		k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
			"title": "Busy", "kind": "block", "starts_at": start, "ends_at": end,
		})
		before := k.matters()
		pay := p.do(http.MethodPost, "/p/intake/api/public/pay", map[string]any{
			"step_token": p.tok, "lead_id": leadID, "amount_cents": feeCents,
		})
		if pay.Code < 400 || k.matters() != before {
			t.Fatalf("taken slot: %d %s matters %d", pay.Code, pay.Body, k.matters())
		}
		if k.moduleCount(`SELECT count(*) FROM leads WHERE id = $1`, leadID) != 1 {
			t.Fatal("the refused payment removed the lead")
		}
	})

	t.Run("approved amount uses the server fee", func(t *testing.T) {
		p := k.public(ua)
		p.start()
		lead := k.wantOne(p.lead(k.email("pay"), k.phone(), "Avery", "Sample"), http.StatusOK, http.StatusCreated)
		leadID := k.str(lead, "lead_id")
		if k.moduleCount(`SELECT count(*) FROM leads WHERE id = $1`, leadID) != 1 {
			t.Fatal("lead missing before payment")
		}
		k.publicBook(p, leadID)
		pay := k.wantOne(p.do(http.MethodPost, "/p/intake/api/public/pay", map[string]any{
			"step_token": p.tok, "lead_id": leadID, "amount_cents": feeCents,
		}), http.StatusOK, http.StatusCreated)
		matter := k.str(pay, "matter_id")
		if k.Count(`SELECT count(*) FROM core.payments WHERE matter_id = $1`, matter) != 0 || pay.JSON["paid"] != false || pay.JSON["fee_status"] != "fee due" {
			t.Fatalf("no-processor booking must leave fee due: %s", pay.Body)
		}
	})

	t.Run("flow off", func(t *testing.T) {
		k.setSetting("public_flow_enabled", "false")
		p := k.public(ua)
		page := p.do(http.MethodGet, "/p/intake/start", nil)
		if page.Code >= 500 {
			t.Fatalf("disabled flow: %d %s", page.Code, page.Body)
		}
		p.tok = stepToken(page.Body)
		if p.tok == "" {
			p.tok = "missing"
		}
		r := p.lead(k.email("off"), k.phone(), "Avery", "Sample")
		if r.Code < 400 {
			t.Fatalf("lead accepted while the public flow is off: %d %s", r.Code, r.Body)
		}
	})
}

func (k *kit) publicBook(p *pub, leadID string) string {
	k.t.Helper()
	slots := k.want(p.do(http.MethodGet, "/p/intake/api/public/slots?step_token="+url.QueryEscape(p.tok), nil), http.StatusOK)
	var body struct {
		Slots []struct {
			Start  string `json:"starts_at"`
			Date   string `json:"date"`
			Time   string `json:"time"`
			Format string `json:"format"`
		} `json:"slots"`
	}
	k.decode(slots, &body)
	var pick struct {
		Start, Date, Time, Format string
	}
	for _, s := range body.Slots {
		if s.Format == "in_person" || s.Format == "" {
			pick.Start, pick.Date, pick.Time, pick.Format = s.Start, s.Date, s.Time, s.Format
			break
		}
	}
	if pick.Start == "" || pick.Date == "" || pick.Time == "" {
		k.t.Fatalf("no public slots: %s", slots.Body)
	}
	if pick.Format == "" {
		pick.Format = "in_person"
	}
	booked := k.wantOne(p.do(http.MethodPost, "/p/intake/api/public/book", map[string]any{
		"step_token": p.tok, "lead_id": leadID, "date": pick.Date, "time": pick.Time, "format": pick.Format,
	}), http.StatusOK, http.StatusCreated)
	if t, _ := booked.JSON["step_token"].(string); t != "" {
		p.tok = t
	}
	return pick.Start
}

func mustTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// MOD-ITK-08: the public flow answers 429 past the rate setting and refuses a tampered step token.
func TestMODITK08PublicLimits(t *testing.T) {
	t.Run("tampered step token", func(t *testing.T) {
		k := installed(t)
		k.firm()
		k.enablePublic()
		p := k.public("SyntheticPublic/1.0")
		p.start()
		if p.tok == "" {
			t.Fatal("start did not embed a step token")
		}
		middle := len(p.tok) / 2
		p.tok = p.tok[:middle] + flip(p.tok[middle]) + p.tok[middle+1:]
		// Supply a valid CSRF for this altered token so the step-token verifier,
		// rather than the earlier CSRF check, must refuse it. The key stays in memory.
		secret, err := intake.New(intake.Config{Core: k.modCore, Token: k.modToken}).GetSecret(context.Background(), "public-step-signing")
		if err != nil {
			t.Fatal("could not read the synthetic session signing key")
		}
		key, err := hex.DecodeString(secret)
		if err != nil {
			t.Fatal("invalid synthetic session signing key")
		}
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte("csrf:intake:" + p.tok))
		p.moduleCSRF = hex.EncodeToString(mac.Sum(nil))
		r := p.lead(k.email("tamper"), k.phone(), "Avery", "Sample")
		if r.Code != http.StatusUnauthorized || k.code(r) != "unauthenticated" || !strings.Contains(r.Body, "This page expired. Go back to the start and try again.") {
			t.Fatalf("tampered token: %d %s", r.Code, r.Body)
		}
		if k.moduleCount(`SELECT count(*) FROM leads`) != 0 {
			t.Fatal("a tampered token recorded a lead")
		}
	})

	t.Run("rate", func(t *testing.T) {
		k := installed(t)
		k.firm()
		k.enablePublic()
		k.setSetting("public_rate_per_minute", "2")
		p := k.public("SyntheticPublic/1.0")
		saw := false
		for i := 0; i < 5; i++ {
			r := p.do(http.MethodGet, "/p/intake/start", nil)
			if r.Code == http.StatusTooManyRequests {
				saw = true
				break
			}
			if r.Code != http.StatusOK {
				t.Fatalf("start %d: %d %s", i, r.Code, r.Body)
			}
		}
		if !saw {
			t.Fatal("no 429 past public_rate_per_minute")
		}
	})
}

func flip(b byte) string {
	if b == 'A' {
		return "B"
	}
	return "A"
}
