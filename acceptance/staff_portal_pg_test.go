package acceptance

import (
	"net/http"
	"strings"
	"testing"

	intake "github.com/CharitonMedia/togavsu-intake"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// clientAccount is a client's portal account as the core has it.
func (k *kit) clientAccount(contact string) map[string]any {
	k.t.Helper()
	return k.Admin.Must(http.StatusOK, "GET", "/api/v1/client-access?contact_id="+contact, nil).JSON
}

// passwordResets counts the new passwords staff requests made the core set.
func (k *kit) passwordResets() int {
	return k.Count(`SELECT count(*) FROM core.audit_log WHERE reason='client_access.password_reset'`)
}

// keptPortal fails unless the client still signs in exactly as before: the same session
// works, no new password was set, and no email names a password.
func (k *kit) keptPortal(mails int) {
	k.t.Helper()
	if r := k.Client.Do("GET", "/api/v1/me", nil); r.Code != http.StatusOK {
		k.t.Fatalf("the client was signed out: %d %s", r.Code, r.Body)
	}
	if k.clientAccount(k.ClientContact)["must_change_password"] != false || k.passwordResets() != 0 {
		k.t.Fatal("the client's password was replaced")
	}
	for _, m := range k.Mail.Messages()[mails:] {
		if strings.Contains(strings.ToLower(m.Data), "password") {
			k.t.Fatalf("the client was emailed about a password:\n%s", m.Data)
		}
	}
}

// A staff call for a client who already has a portal account leaves the account alone.
func TestStaffCallKeepsPortalAccount(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	before := len(k.Mail.Messages())
	call := phoneIn{first: "Cleo", last: "Client", email: "cleo@client.example", phone: k.phone(), contact: k.ClientContact, method: "check", force: true}

	booked := k.want(k.postPhone(coretest.Staff, call), http.StatusCreated)
	if k.str(booked, "portal_status") != "existing" {
		t.Fatalf("portal status: %s", booked.Body)
	}
	k.keptPortal(before)
	id := k.str(booked, "id")
	page := k.want(k.do(coretest.Staff, "GET", "/phone-intake/"+id, "", nil), http.StatusOK).Body
	if !strings.Contains(page, "already has a portal account") || strings.Contains(page, "Portal account made.") || strings.Contains(page, "portal-retry") {
		t.Fatalf("the saved call does not say the account was left alone:\n%s", page)
	}

	// The button for a call saved before this, or after a failed try, finds the account too.
	for _, earlier := range []string{"not_yet", "not_made"} {
		if _, err := k.ModuleDB(intake.ID).Exec(`UPDATE intake_calls SET portal_status=$2 WHERE id=$1`, id, earlier); err != nil {
			t.Fatal(err)
		}
		retry := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake/"+id+"/portal-retry", "", map[string]any{}), http.StatusOK)
		if k.str(retry, "portal_status") != "existing" {
			t.Fatalf("retry from %s: %s", earlier, retry.Body)
		}
		k.keptPortal(before)
	}

	// An account the firm turned off stays off.
	k.Admin.Must(http.StatusOK, "POST", "/api/v1/users/"+k.Client.ID+"/deactivate", nil)
	before = len(k.Mail.Messages())
	off := k.want(k.postPhone(coretest.Staff, call), http.StatusCreated)
	if k.str(off, "portal_status") != "turned_off" || k.clientAccount(k.ClientContact)["active"] != false {
		t.Fatalf("a turned-off account changed: %s", off.Body)
	}
	for _, m := range k.Mail.Messages()[before:] {
		if strings.Contains(m.Data, "portal") {
			t.Fatalf("a client who can't sign in was sent to the portal:\n%s", m.Data)
		}
	}
}

// The first call makes the account. Later calls for the same client leave it as it is.
func TestStaffCallsMakeOnePortalAccount(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	in := phoneIn{email: k.email("twice"), phone: k.phone(), method: "check"}
	first := k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
	if k.str(first, "portal_status") != "made" {
		t.Fatalf("first call: %s", first.Body)
	}
	contact := k.str(first, "contact_id")
	user := k.clientAccount(contact)["user_id"]
	before := len(k.Mail.Messages())
	in.contact, in.force = contact, true
	second := k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
	if k.str(second, "portal_status") != "existing" || k.clientAccount(contact)["user_id"] != user || k.passwordResets() != 0 {
		t.Fatalf("second call touched the account: %s", second.Body)
	}
	for _, m := range k.Mail.Messages()[before:] {
		if strings.Contains(strings.ToLower(m.Data), "password") {
			t.Fatalf("the second call emailed a password:\n%s", m.Data)
		}
	}
}
