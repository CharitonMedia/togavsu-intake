package acceptance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The phone intake form's choices are readable as JSON, so a bot fills the same form
// staff see.
func TestBotParityPhoneOptions(t *testing.T) {
	k := installed(t)
	k.firm()
	r := k.want(k.do(coretest.Staff, "GET", "/api/phone-intake/options", "", nil), http.StatusOK)
	var got struct {
		PracticeAreas []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"practice_areas"`
		ReferralSources []string `json:"referral_sources"`
		SituationLength int      `json:"situation_length"`
		Formats         []string `json:"formats"`
	}
	k.decode(r, &got)
	if len(got.ReferralSources) == 0 || got.SituationLength <= 0 || len(got.Formats) != 3 {
		t.Fatalf("options: %s", r.Body)
	}
	page := k.want(k.do(coretest.Staff, "GET", "/phone-intake", "", nil), http.StatusOK).Body
	for _, source := range got.ReferralSources {
		if !strings.Contains(page, `value="`+source+`"`) {
			t.Errorf("referral source %q is in the API but not on the form", source)
		}
	}
	for _, area := range got.PracticeAreas {
		if !strings.Contains(page, `value="`+area.ID+`"`) {
			t.Errorf("practice area %s is in the API but not on the form", area.Name)
		}
	}

	t.Run("context token", func(t *testing.T) {
		for _, tok := range []string{"", "not-a-context-token"} {
			r := k.doTok(k.Staff, tok, "GET", "/api/phone-intake/options", nil)
			if r.Code != http.StatusUnauthorized {
				t.Errorf("token %q: %d %s", tok, r.Code, r.Body)
			}
		}
	})
	t.Run("role", func(t *testing.T) {
		r := k.do(coretest.ClientRole, "GET", "/api/phone-intake/options", k.Open, nil)
		if r.Code != http.StatusForbidden && r.Code != http.StatusNotFound {
			t.Fatalf("client read phone intake options: %d %s", r.Code, r.Body)
		}
	})
}

// GET /api/sends lists the open questionnaires a viewer can open: the list a client
// sees on the questionnaire tab, and staff see on a matter, without walled matters.
func TestBotParityOpenSends(t *testing.T) {
	k := installed(t)
	k.firm()
	k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": k.Walled, "contact_id": k.ClientContact, "role": "client"})
	open := k.sendForm("", k.Open, k.ClientContact)
	walled := k.sendForm("", k.Walled, k.ClientContact)
	other := k.person("Riley", "Placeholder", k.email("other"), k.phone())
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": k.Open, "contact_id": other, "role": "client"})
	unowned := k.str(k.want(k.do(coretest.Attorney, "POST", "/api/matters/"+k.Open+"/questionnaires", k.Open, map[string]any{
		"contact_id": other, "send_again": true,
	}), http.StatusCreated), "id")

	ids := func(r coretest.Resp) map[string]bool {
		t.Helper()
		var body struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		k.decode(r, &body)
		out := map[string]bool{}
		for _, d := range body.Data {
			out[d.ID] = true
		}
		return out
	}

	staff := ids(k.want(k.do(coretest.Staff, "GET", "/api/sends", "", nil), http.StatusOK))
	if !staff[open] || !staff[unowned] || staff[walled] {
		t.Fatalf("staff list: %v (open %s, unowned %s, walled %s)", staff, open, unowned, walled)
	}
	attorney := ids(k.want(k.do(coretest.Attorney, "GET", "/api/sends?matter_id="+k.Walled, "", nil), http.StatusOK))
	if !attorney[walled] || attorney[open] {
		t.Fatalf("attorney list on the walled matter: %v", attorney)
	}
	client := ids(k.want(k.do(coretest.ClientRole, "GET", "/api/sends", k.Open, nil), http.StatusOK))
	if !client[open] || client[unowned] {
		t.Fatalf("client list: %v (own %s, other client's %s)", client, open, unowned)
	}

	t.Run("context token", func(t *testing.T) {
		for _, tok := range []string{"", "not-a-context-token"} {
			r := k.doTok(k.Staff, tok, "GET", "/api/sends", nil)
			if r.Code != http.StatusUnauthorized {
				t.Errorf("token %q: %d %s", tok, r.Code, r.Body)
			}
		}
	})
	t.Run("role", func(t *testing.T) {
		r := k.do(coretest.Accountant, "GET", "/api/sends", "", nil)
		if r.Code != http.StatusForbidden && r.Code != http.StatusNotFound {
			t.Fatalf("accountant listed questionnaires: %d %s", r.Code, r.Body)
		}
	})
}
