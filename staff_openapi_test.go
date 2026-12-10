package intake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStaffOpenAPI(t *testing.T) {
	rec := httptest.NewRecorder()
	New(Config{}).openapi(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	for _, rt := range []struct{ method, path string }{
		{"post", "/api/phone-intake"}, {"get", "/api/phone-intake/{id}"}, {"post", "/api/phone-intake/{id}/portal-retry"}, {"post", "/api/calls/{id}/portal"}, {"get", "/api/home"}, {"get", "/api/leads/{id}"}, {"post", "/api/leads/{id}/resolve"}, {"get", "/api/slots"}, {"get", "/api/payment-methods"}, {"get", "/api/widget/week"}, {"get", "/api/settings/status"}, {"get", "/api/phone-intake/options"},
	} {
		op := paths[rt.path].(map[string]any)[rt.method].(map[string]any)
		responses := op["responses"].(map[string]any)
		schema := responses["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if schema["type"] != "object" || len(schema["properties"].(map[string]any)) == 0 {
			t.Fatalf("no concrete success schema for %s", rt.path)
		}
		if rt.method == "post" {
			if _, ok := op["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"]; !ok {
				t.Fatalf("no request schema for %s", rt.path)
			}
		}
	}
	phone := paths["/api/phone-intake"].(map[string]any)["post"].(map[string]any)
	request := phone["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	required := map[string]bool{}
	for _, name := range request["required"].([]any) {
		required[name.(string)] = true
	}
	for _, name := range []string{"first_name", "last_name", "email", "phone", "practice_area_id"} {
		if !required[name] {
			t.Errorf("phone request does not require %s", name)
		}
	}
	found := false
	for _, p := range phone["parameters"].([]any) {
		if p.(map[string]any)["name"] == "Idempotency-Key" {
			found = true
		}
	}
	if !found {
		t.Fatal("phone idempotency header undocumented")
	}
	if _, ok := phone["responses"].(map[string]any)["409"]; !ok {
		t.Fatal("duplicate guard response undocumented")
	}
}

func TestStaffAppointmentValidationStaysJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/phone-intake", strings.NewReader(`{"appointment_choice":"book"}`))
	req.Header.Set("Content-Type", "application/json")
	New(Config{}).phoneIntakeAPI(rec, req, viewer{})
	if rec.Code != http.StatusUnprocessableEntity || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("agent validation returned %d %s", rec.Code, rec.Body.String())
	}
}
