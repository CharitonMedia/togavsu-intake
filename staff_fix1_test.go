package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStaffPhoneNormalization(t *testing.T) {
	for _, tc := range []struct{ raw, country, want string }{
		{"660-555-0123", "1", "+16605550123"},
		{"1 (660) 555-0123", "1", "+16605550123"},
		{"+16605550123", "44", "+16605550123"},
		{"+442079460123", "1", "+442079460123"},
		{"2079460123", "44", "+442079460123"},
		{"+1 (660) 555-0123", "44", "+16605550123"},
		{"", "1", ""}, {"abc6605550123", "1", ""}, {"+06605550123", "1", ""},
		{"123", "1", ""}, {"123456789012345", "1", ""}, {"１２３４５６７８９", "1", ""},
	} {
		got, err := normalizePhone(tc.raw, tc.country)
		if tc.want == "" {
			if err == nil || !strings.Contains(err.Error(), "Please enter the phone number with its area code") {
				t.Errorf("%q accepted or missing plain instruction: %q %v", tc.raw, got, err)
			}
		} else if err != nil || got != tc.want {
			t.Errorf("%q: got %q, %v; want %q", tc.raw, got, err, tc.want)
		}
	}
}

func TestStaffBillingDefaults(t *testing.T) {
	for _, tc := range []struct{ name, setting, area, want string }{
		{"hourly default", `{}`, "area-a", "hourly"},
		{"flat fee", `{"area-a":"flat"}`, "area-a", "flat"},
		{"per area", `{"area-a":"flat","area-b":"hourly"}`, "area-b", "hourly"},
		{"other area", `{"area-a":"flat"}`, "area-c", "hourly"},
		{"invalid JSON", `[`, "area-a", ""},
		{"unsupported billing", `{"area-a":"mixed"}`, "area-a", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/modules/intake/settings":
					writeJSON(w, http.StatusOK, []map[string]string{{"key": "default_billing_types_json", "value": tc.setting}})
				case "/api/v1/matters":
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if body["billing_type"] != tc.want || body["practice_area_id"] != tc.area {
						t.Errorf("wrong create default: %v", body)
					}
					writeJSON(w, http.StatusCreated, map[string]string{"id": "synthetic-matter"})
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer core.Close()
			s := New(Config{Core: core.URL, HTTP: core.Client()})
			m, err := s.createMatter(context.Background(), "", "", "Avery Sample", tc.area, "2026-12-08")
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "Intake settings") {
					t.Fatalf("invalid billing setting accepted: %v", err)
				}
			} else if err != nil || m.ID == "" {
				t.Fatalf("create matter: %v", err)
			}
		})
	}
}

func TestStaffSlotScriptPrefix(t *testing.T) {
	raw, err := pagesFS.ReadFile("pages/staff.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "/m/intake") || !strings.Contains(string(raw), "form.dataset.prefix+'/api/slots?'") {
		t.Fatal("slot requests must use the prefix rendered on the form")
	}
}
