package acceptance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The form asks who is calling and which matter it is before it takes a card. The check
// answers what a save would, writes nothing, and is satisfied by the same choices.
func TestPhoneCheckAsksBeforeTheCard(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	email, phone := k.email("twin"), k.phone()
	a := k.person("Avery", "Sample", email, "")
	b := k.person("Avery", "Sample", "", phone)
	rows := func() int {
		return k.Count(`SELECT count(*) FROM core.contacts`) + k.Count(`SELECT count(*) FROM core.matters`) + k.moduleCount(`SELECT count(*) FROM call_drafts`) + k.moduleCount(`SELECT count(*) FROM card_intents`)
	}
	before := rows()
	check := func(in phoneIn, more map[string]any) coretest.Resp {
		body := k.phoneBody(in)
		for key, v := range more {
			body[key] = v
		}
		return k.do(coretest.Staff, "POST", "/api/phone-intake/check", "", body)
	}
	r := k.want(check(phoneIn{email: email, phone: phone, method: "card"}, nil), http.StatusConflict)
	if k.code(r) != "ambiguous_contact" || !hasAll(k.ids(r, "contacts"), a, b) || !strings.Contains(r.Body, "Same email") || !strings.Contains(r.Body, "Same phone") {
		t.Fatalf("the check didn't ask who is calling: %s", r.Body)
	}
	k.want(check(phoneIn{email: email, phone: phone, contact: a}, nil), http.StatusOK)
	k.want(check(phoneIn{email: email, phone: phone}, map[string]any{"new_contact": true}), http.StatusOK)
	// A household shares a phone. The one with the caller's name is the caller.
	home := k.phone()
	k.person("Riley", "Placeholder", "", home)
	avery := k.person("Avery", "Sample", "", home)
	k.want(check(phoneIn{email: k.email("new"), phone: home}, nil), http.StatusOK)
	if got := rows(); got != before+2 {
		t.Fatalf("a check wrote something: %d rows, %d before", got, before)
	}
	saved := k.want(k.postPhone(coretest.Staff, phoneIn{email: k.email("new"), phone: home, method: "check"}), http.StatusCreated)
	if k.str(saved, "contact_id") != avery {
		t.Fatalf("the save picked another person: %s", saved.Body)
	}
	// Avery has a matter in this area now, so the next call asks about it, before a card.
	r = k.want(check(phoneIn{email: k.email("new"), phone: home, method: "card"}, nil), http.StatusConflict)
	if k.code(r) != "existing_matter" {
		t.Fatalf("the check didn't ask about the matter: %s", r.Body)
	}
	k.want(check(phoneIn{email: k.email("new"), phone: home, force: true}, nil), http.StatusOK)
	k.want(k.do(coretest.ClientRole, "POST", "/api/phone-intake/check", k.Open, k.phoneBody(phoneIn{email: email, phone: phone})), http.StatusForbidden)
}
