package acceptance

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// proBonoMarker is the ID of the firm's Pro bono marker.
func (k *kit) proBonoMarker() string {
	k.t.Helper()
	r := k.Admin.Must(http.StatusOK, "GET", "/api/v1/marker-definitions", nil)
	var page struct {
		Data []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.Body), &page); err != nil {
		k.t.Fatal(err)
	}
	for _, def := range page.Data {
		if def.Label == "Pro bono" {
			return def.ID
		}
	}
	k.t.Fatalf("the core has no Pro bono marker: %s", r.Body)
	return ""
}

// proBonoPins counts the Pro bono markers pinned to a matter. The core keeps the
// matter's pro_bono field as that marker.
func (k *kit) proBonoPins(matter string) int {
	k.t.Helper()
	marker := k.proBonoMarker()
	r := k.Admin.Must(http.StatusOK, "GET", "/api/v1/matter-markers?matter_id="+matter, nil)
	var page struct {
		Data []struct {
			MarkerID string `json:"marker_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.Body), &page); err != nil {
		k.t.Fatal(err)
	}
	n := 0
	for _, pin := range page.Data {
		if pin.MarkerID == marker {
			n++
		}
	}
	return n
}

func (k *kit) coreMatter(id string) map[string]any {
	k.t.Helper()
	return k.Admin.Must(http.StatusOK, "GET", "/api/v1/matters/"+id, nil).JSON
}

// A pro bono phone call makes a matter with billing type pro bono and the matter's own
// pro bono field set. Sending the call again changes nothing more.
func TestPhoneProBonoSetsTheMatterField(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	in := phoneIn{email: k.email("pro-bono"), phone: k.phone(), method: "pro_bono", key: "pro-bono-call"}
	in.date, in.clock = k.bookable(false)
	first := k.want(k.postPhone(coretest.Staff, in), http.StatusCreated)
	matter := k.str(first, "matter_id")
	if m := k.coreMatter(matter); m["billing_type"] != "pro_bono" || m["pro_bono"] != true {
		t.Fatalf("pro bono call's matter: billing_type=%v pro_bono=%v", m["billing_type"], m["pro_bono"])
	}
	if n := k.moduleCount(`SELECT count(*) FROM retry_requests WHERE idempotency_key=$1`, in.key+":pro-bono"); n != 1 {
		t.Fatalf("%d saved pro bono requests, want 1 under its own key", n)
	}
	matters, updated := k.matters(), k.coreMatter(matter)["updated_at"]
	again := k.postPhone(coretest.Staff, in)
	if again.Code != http.StatusCreated && again.Code != http.StatusOK {
		t.Fatalf("the same call again: %d %s", again.Code, again.Body)
	}
	if k.str(again, "matter_id") != matter || k.matters() != matters || k.proBonoPins(matter) != 1 {
		t.Fatalf("the same call again made more: matter %s, %d matters, %d pro bono markers", k.str(again, "matter_id"), k.matters(), k.proBonoPins(matter))
	}
	if m := k.coreMatter(matter); m["pro_bono"] != true || m["billing_type"] != "pro_bono" || m["updated_at"] != updated {
		t.Fatalf("the same call again changed the matter: %v", m)
	}
}

// A firm can turn its Pro bono marker off, and the core then refuses the field. The call
// still finishes, and the matter's billing type says pro bono.
func TestPhoneProBonoWithTheMarkerTurnedOff(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/marker-definitions/"+k.proBonoMarker(), map[string]any{"active": false})
	r := k.want(k.postPhone(coretest.Staff, phoneIn{email: k.email("marker-off"), phone: k.phone(), method: "pro_bono"}), http.StatusCreated)
	matter := k.str(r, "matter_id")
	if m := k.coreMatter(matter); m["billing_type"] != "pro_bono" || m["pro_bono"] != false {
		t.Fatalf("marker off: billing_type=%v pro_bono=%v", m["billing_type"], m["pro_bono"])
	}
	if k.str(r, "calendar_event_id") == "" || k.moduleCount(`SELECT count(*) FROM intake_calls WHERE matter_id=$1`, matter) != 1 {
		t.Fatalf("the call did not finish: %s", r.Body)
	}
	if !strings.Contains(k.logs.String(), "the Pro bono marker is turned off") {
		t.Fatalf("the refusal was not logged:\n%s", k.logs.String())
	}
}

// Only a new matter from a pro bono call gets the field. A waived call, a paid call and
// a pro bono call attached to a matter the firm already has leave it alone.
func TestPhoneLeavesProBonoAloneOtherwise(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	for _, method := range []string{"waived", "check"} {
		in := phoneIn{email: k.email(method), phone: k.phone(), method: method, key: "not-pro-bono-" + method}
		matter := k.str(k.want(k.postPhone(coretest.Staff, in), http.StatusCreated), "matter_id")
		if m := k.coreMatter(matter); m["pro_bono"] != false || k.proBonoPins(matter) != 0 {
			t.Fatalf("%s call set pro_bono: %v", method, m["pro_bono"])
		}
		if n := k.moduleCount(`SELECT count(*) FROM retry_requests WHERE idempotency_key=$1`, in.key+":pro-bono"); n != 0 {
			t.Fatalf("%s call sent a pro bono update", method)
		}
	}

	email, phone := k.email("attached"), k.phone()
	contact := k.person("Avery", "Sample", email, phone)
	existing := k.openMatter("Sample v. Placeholder", contact, k.PracticeArea)
	in := phoneIn{email: email, phone: phone, method: "pro_bono", key: "attached-pro-bono", contact: contact}
	body := k.phoneBody(in)
	body["attach_matter_id"] = existing
	r := k.want(k.do(coretest.Staff, "POST", "/api/phone-intake", "", body, "Idempotency-Key", in.key), http.StatusCreated)
	if k.str(r, "matter_id") != existing {
		t.Fatalf("the call was not attached: %s", r.Body)
	}
	if m := k.coreMatter(existing); m["pro_bono"] != false || m["billing_type"] != "hourly" || k.proBonoPins(existing) != 0 {
		t.Fatalf("attached matter changed: billing_type=%v pro_bono=%v", m["billing_type"], m["pro_bono"])
	}
	if n := k.moduleCount(`SELECT count(*) FROM retry_requests WHERE idempotency_key=$1`, in.key+":pro-bono"); n != 0 {
		t.Fatal("attached call sent a pro bono update")
	}
}
