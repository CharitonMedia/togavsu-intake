package acceptance

import (
	"html"
	"net/http"
	"strings"
	"testing"

	intake "github.com/CharitonMedia/togavsu-intake"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// moduleTables is every table and view the spec's data section names.
var moduleTables = []string{
	"forms", "form_versions", "triage_maps", "disqualifier_rules", "form_sends", "answers", "answer_edits",
	"leads", "intake_calls", "bookings", "uploads", "received_events", "public_rate_hits", "intake_summary", "identifier_copies", "online_forms", "review_areas", "review_area_details", "lead_password_links", "case_reviews", "same_day_requests",
}

type permission struct {
	Scope    string `json:"scope"`
	Reason   string `json:"reason"`
	Required bool   `json:"required"`
	Approved bool   `json:"approved"`
}

func (k *kit) permissions() []permission {
	k.t.Helper()
	var v struct {
		Permissions []permission `json:"permissions"`
	}
	k.decode(k.Admin.Must(http.StatusOK, "GET", "/api/v1/modules/"+intake.ID, nil), &v)
	return v.Permissions
}

// decide posts the admin's decisions: decline for the scopes named, approve for the rest.
func (k *kit) decide(decline ...string) coretest.Resp {
	k.t.Helper()
	var ds []map[string]string
	for _, p := range k.permissions() {
		d := "approve"
		for _, s := range decline {
			if s == p.Scope {
				d = "decline"
			}
		}
		ds = append(ds, map[string]string{"scope": p.Scope, "decision": d})
	}
	return k.Admin.Do("POST", "/api/v1/modules/"+intake.ID+"/permissions", map[string]any{"decisions": ds})
}

// MOD-ITK-01: the signed package installs; the core creates mod_intake and lists every
// scope, public page and public operation. Declining a required scope cancels the install.
func TestMODITK01Install(t *testing.T) {
	k := newKit(t)
	k.Install(k.signed)
	if len(k.Runtime.Deployments()) != 0 || k.SchemaExists(intake.ID) {
		t.Fatal("the module ran before approval")
	}
	f, _ := installable(t)
	m, err := modulekit.ParseManifest(f[modulekit.ManifestFile])
	if err != nil {
		t.Fatal(err)
	}
	perms := map[string]permission{}
	for _, p := range k.permissions() {
		perms[p.Scope] = p
	}
	if asked := len(m.Permissions) + len(m.Network); len(perms) != asked {
		t.Fatalf("%d permissions listed, the manifest asks %d", len(perms), asked)
	}
	tab := html.UnescapeString(k.Admin.Must(http.StatusOK, "GET", "/admin?tab=modules", nil).Body)
	var noReason []string
	for _, p := range m.Permissions {
		got, ok := perms[p.Scope]
		if !ok || got.Required != p.IsRequired() || got.Approved || got.Reason != p.Reason {
			t.Errorf("permission %s: %+v", p.Scope, got)
		}
		if !strings.Contains(tab, `name="scope:`+p.Scope+`"`) {
			t.Errorf("the Modules tab offers no decision on %s", p.Scope)
		}
		if !strings.Contains(tab, p.Reason) {
			noReason = append(noReason, p.Scope)
		}
	}
	if !strings.Contains(tab, `id="public-intake"`) {
		t.Fatal("the Modules tab does not list intake's public pages")
	}
	for _, pg := range m.PublicPages {
		if !strings.Contains(tab, pg.Path) {
			t.Errorf("public page %s is not on the Modules tab", pg.Path)
		}
	}
	for _, op := range m.PublicOperations {
		if !strings.Contains(tab, op) {
			t.Errorf("public operation %s is not on the Modules tab", op)
		}
	}
	k.ApproveAll(intake.ID)
	if dep := k.Last(intake.ID); dep.Version != intake.Version || dep.Secrets["togavsu_db_schema"] != "mod_intake" {
		t.Fatalf("deployment %+v", dep)
	}
	for _, name := range moduleTables {
		if n := k.Count(`SELECT count(*) FROM information_schema.tables WHERE table_schema = 'mod_intake' AND table_name = $1`, name); n != 1 {
			t.Errorf("mod_intake.%s is missing", name)
		}
	}
	k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK)
	k.want(k.do(coretest.Staff, "GET", "/phone-intake", "", nil), http.StatusOK)

	t.Run("declining a required scope cancels", func(t *testing.T) {
		k := newKit(t)
		k.Install(k.signed)
		if r := k.decide("contacts:write"); r.Code != http.StatusConflict && r.Code != http.StatusUnprocessableEntity {
			t.Fatalf("decline: %d %s", r.Code, r.Body)
		}
		var v struct {
			Status string `json:"status"`
		}
		r := k.Admin.Do("GET", "/api/v1/modules/"+intake.ID, nil)
		if r.Code == http.StatusOK {
			k.decode(r, &v)
		}
		if (r.Code != http.StatusNotFound && v.Status != "cancelled") || len(k.Runtime.Deployments()) != 0 || k.SchemaExists(intake.ID) {
			t.Fatalf("after declining contacts:write: %d %s, %d deployments", r.Code, r.Body, len(k.Runtime.Deployments()))
		}
		if k.ctx(coretest.Staff, "") != "" {
			t.Fatal("a cancelled module issues context tokens")
		}
	})

	t.Run("permission reasons", func(t *testing.T) {
		if len(noReason) > 0 {
			t.Error("CORE-36: the Modules tab shows no permission reason for " + strings.Join(noReason, ", "))
		}
	})
}
