package acceptance

import (
	"net/http"
	"strings"
	"testing"

	intake "github.com/CharitonMedia/togavsu-intake"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// screenActions are the JSON endpoints for the screens in the spec. The module serves
// each of them under /m/intake and lists them in its OpenAPI document and help guide.
var screenActions = []struct{ method, path string }{
	{"POST", "/api/phone-intake"},
	{"POST", "/api/phone-intake/check"},
	{"GET", "/api/phone-intake/options"},
	{"GET", "/api/phone-intake/{id}"},
	{"POST", "/api/phone-intake/{id}/portal-retry"},
	{"GET", "/api/slots"},
	{"GET", "/api/payment-methods"},
	{"GET", "/api/matters/{matter_id}/questionnaires"},
	{"POST", "/api/matters/{matter_id}/questionnaires"},
	{"GET", "/api/sends"},
	{"GET", "/api/sends/{id}"},
	{"POST", "/api/sends/{id}/autosave"},
	{"POST", "/api/sends/{id}/answers"},
	{"POST", "/api/sends/{id}/submit"},
	{"GET", "/api/sends/{id}/answers/{question_id}"},
	{"POST", "/api/sends/{id}/answers/{question_id}"},
	{"POST", "/api/sends/{id}/uploads"},
	{"POST", "/api/sends/{id}/uploads/parts"},
	{"POST", "/api/sends/{id}/uploads/parts/{upload_id}"},
	{"POST", "/api/sends/{id}/uploads/parts/{upload_id}/finish"},
	{"DELETE", "/api/uploads/{id}"},
	{"DELETE", "/api/sends/{id}/uploads/{upload_id}"},
	{"GET", "/api/forms"},
	{"POST", "/api/forms"},
	{"GET", "/api/forms/{id}"},
	{"POST", "/api/forms/{id}"},
	{"POST", "/api/forms/{id}/versions"},
	{"GET", "/api/forms/{id}/preview"},
}

// MOD-ITK-17: every screen action has an agent endpoint, including phone intake.
func TestMODITK17Agents(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setFee()
	doc := k.moduleDoc()
	var missing []string
	for _, a := range screenActions {
		if !op(doc, a.method, a.path) {
			missing = append(missing, a.method+" "+a.path)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("openapi is missing %s", strings.Join(missing, ", "))
	}
	help := k.Admin.Must(http.StatusOK, "GET", "/api/v1/help/modules/"+intake.ID+"/pages", nil).Body
	if !strings.Contains(help, "/m/intake/api/") || !strings.Contains(help, "openapi.json") {
		t.Fatalf("help guide does not list the agent endpoints: %s", help)
	}
	widget := k.want(k.do(coretest.Staff, "GET", "/widget/week", "", nil), http.StatusOK)
	if !strings.Contains(strings.ToLower(widget.Body), "intake") {
		t.Fatalf("widget: %s", widget.Body)
	}
	if k.do(coretest.Accountant, "GET", "/widget/week", "", nil).Code == http.StatusOK {
		t.Fatal("the widget is offered to the accountant")
	}

	agent := k.AgentToken(coretest.Admin, "modules:read", "contacts:read", "contacts:write", "matters:read", "matters:write",
		"calendar:read", "calendar:write", "notes:write", "events:write", "settings:read", "payments:write")
	ctx := agent.Must(http.StatusCreated, "POST", "/api/v1/modules/"+intake.ID+"/context-tokens", map[string]any{})
	tok, _ := ctx.JSON["token"].(string)
	if tok == "" {
		t.Fatal("the agent received no context token")
	}
	email, phone := k.email("agent"), k.phone()
	body := k.phoneBody(phoneIn{email: email, phone: phone, method: "check"})
	body["idempotency_key"] = "itk-agent"
	r := agent.Do("POST", at("/api/phone-intake", tok), body)
	k.want(r, http.StatusCreated)
	if k.str(r, "matter_id") == "" {
		t.Fatal("agent phone intake wrote no matter")
	}
	home := agent.Do("GET", at("/api/openapi.json", tok), nil)
	if home.Code != http.StatusOK || !strings.Contains(home.Body, "/api/phone-intake") {
		t.Fatalf("agent openapi: %d %s", home.Code, home.Body)
	}
	// Paths are relative to the server url, so /api/phone-intake is /m/intake/api/phone-intake.
	servers, _ := home.JSON["servers"].([]any)
	if len(servers) != 1 || servers[0].(map[string]any)["url"] != "/m/"+intake.ID {
		t.Fatalf("agent openapi servers: %v", home.JSON["servers"])
	}
}

func (k *kit) moduleDoc() map[string]any {
	k.t.Helper()
	r := k.want(k.do(coretest.Staff, "GET", "/api/openapi.json", "", nil), http.StatusOK)
	var doc map[string]any
	k.decode(r, &doc)
	return doc
}

func op(doc map[string]any, method, path string) bool {
	paths, _ := doc["paths"].(map[string]any)
	item, _ := paths["/m/"+intake.ID+path].(map[string]any)
	if item == nil {
		item, _ = paths[path].(map[string]any)
	}
	_, ok := item[strings.ToLower(method)]
	return ok
}
