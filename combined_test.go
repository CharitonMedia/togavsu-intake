package intake

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
)

func TestCombinedTemplates(t *testing.T) {
	root, err := pagesRoot()
	if err != nil {
		t.Fatal(err)
	}
	files, err := fs.Glob(root, "*.html")
	if err != nil {
		t.Fatal(err)
	}
	definitions := map[string]string{}
	define := regexp.MustCompile(`\{\{define "([^"]+)"\}\}`)
	for _, file := range files {
		raw, err := fs.ReadFile(root, file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range define.FindAllSubmatch(raw, -1) {
			name := string(match[1])
			if previous, exists := definitions[name]; exists {
				t.Errorf("template %s is defined in both %s and %s", name, previous, file)
			}
			definitions[name] = file
		}
	}
	templates, err := pageTemplates()
	if err != nil {
		t.Fatal(err)
	}
	// Execute all named templates from both lanes, including the shared layout
	// and public pages. Real browser submissions are covered in acceptance.
	data := map[string]any{
		"Title": "Intake", "Context": "", "Status": http.StatusNotFound,
		"ID": "sample-form", "SendID": "sample-send",
		"Input": phoneRequest{}, "Call": map[string]any{}, "Lead": map[string]any{"step": "lead"},
		"Send": map[string]any{}, "Body": map[string]any{},
	}
	for name := range definitions {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := templates.ExecuteTemplate(&out, name, data); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCombinedScripts(t *testing.T) {
	h := New(Config{}).Handler()
	for _, name := range []string{"app.js", "staff.js", "forms.js"} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/"+name, nil))
			if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
				t.Fatalf("script %s: status %d, %d bytes", name, rec.Code, rec.Body.Len())
			}
		})
	}
}

func TestCombinedHomeOpenAPI(t *testing.T) {
	rec := httptest.NewRecorder()
	New(Config{}).openapi(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/home", Prefix + "/api/home"} {
		op := doc["paths"].(map[string]any)[path].(map[string]any)["get"].(map[string]any)
		schema := op["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		if props["next_cursor"] == nil {
			t.Fatal("home schema lost calls and leads pagination")
		}
		for _, section := range []string{"submitted", "flags"} {
			item := props[section].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
			for _, field := range []string{"matter_name", "matter_number", "client_name", "form_name", "date", "url"} {
				if item[field] == nil {
					t.Errorf("%s %s schema lacks %s", path, section, field)
				}
			}
		}
	}
}
