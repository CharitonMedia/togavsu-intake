package intake

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

type apiDoc struct {
	Servers []struct {
		URL string `json:"url"`
	} `json:"servers"`
	Paths map[string]map[string]struct {
		OperationID string         `json:"operationId"`
		Summary     string         `json:"summary"`
		Parameters  any            `json:"parameters"`
		Responses   map[string]any `json:"responses"`
	} `json:"paths"`
}

func servedDoc(t *testing.T) apiDoc {
	t.Helper()
	rec := httptest.NewRecorder()
	New(Config{}).Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/openapi.json: %d", rec.Code)
	}
	var doc apiDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// Every registered /api/ route is in the served openapi.json once, with a unique
// operationId and a summary, so the core can offer it to bots as a tool.
func TestOpenAPIListsEveryRoute(t *testing.T) {
	doc := servedDoc(t)
	if len(doc.Servers) != 1 || doc.Servers[0].URL != Prefix {
		t.Fatalf("servers: %+v, want one with url %s", doc.Servers, Prefix)
	}
	registered := 0
	for _, rt := range New(Config{}).routes() {
		if !strings.HasPrefix(rt.Path, "/api/") || rt.Path == "/api/openapi.json" || rt.Path == "/api/{$}" {
			continue
		}
		registered++
		if rt.Page {
			t.Errorf("%s %s is under /api/ but marked as a page", rt.Method, rt.Path)
		}
		if _, ok := doc.Paths[rt.Path][strings.ToLower(rt.Method)]; !ok {
			t.Errorf("%s %s is registered but missing from openapi.json", rt.Method, rt.Path)
		}
	}
	seen := map[string]string{}
	listed := 0
	for path, ops := range doc.Paths {
		if !strings.HasPrefix(path, "/api/") {
			t.Errorf("path %s is not relative to the server url", path)
		}
		for method, op := range ops {
			listed++
			where := strings.ToUpper(method) + " " + path
			if op.OperationID == "" {
				t.Errorf("%s has no operationId", where)
			}
			if strings.TrimSpace(op.Summary) == "" {
				t.Errorf("%s has no summary", where)
			}
			if prev, dup := seen[op.OperationID]; dup {
				t.Errorf("operationId %s is on both %s and %s", op.OperationID, prev, where)
			}
			seen[op.OperationID] = where
			if _, isList := op.Parameters.([]any); op.Parameters != nil && !isList {
				t.Errorf("%s parameters is not a list", where)
			}
		}
	}
	if listed != registered {
		t.Errorf("openapi.json lists %d operations, the routes register %d", listed, registered)
	}
}

var (
	pageAction = regexp.MustCompile(`(?is)<form[^>]*method="post"[^>]*action="(?:\{\{prefix\}\}|/p/intake)(/api/[^"]+)"`)
	pageUpload = regexp.MustCompile(`data-upload="\{\{prefix\}\}(/api/[^"]+)"`)
	tplIf      = regexp.MustCompile(`\{\{(?:if [^}]*|end)\}\}`)
	tplValue   = regexp.MustCompile(`\{\{[^}]+\}\}`)
)

// Every form and upload a person can post from a page goes to an endpoint in openapi.json.
func TestOpenAPICoversPageForms(t *testing.T) {
	doc := servedDoc(t)
	found := 0
	err := fs.WalkDir(pagesFS, "pages", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".html") {
			return err
		}
		raw, err := pagesFS.ReadFile(name)
		if err != nil {
			return err
		}
		var actions []string
		for _, m := range pageAction.FindAllStringSubmatch(string(raw), -1) {
			actions = append(actions, m[1])
		}
		for _, m := range pageUpload.FindAllStringSubmatch(string(raw), -1) {
			actions = append(actions, m[1])
		}
		for _, a := range actions {
			found++
			path := tplValue.ReplaceAllString(tplIf.ReplaceAllString(a, ""), "{x}")
			ok := false
			for p, ops := range doc.Paths {
				if _, post := ops["post"]; post && samePath(p, path) {
					ok = true
				}
			}
			if !ok {
				t.Errorf("a form in %s posts to %s, which openapi.json doesn't list", name, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Fatal("no forms found in pages/")
	}
}

func samePath(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if strings.HasPrefix(as[i], "{") || strings.HasPrefix(bs[i], "{") {
			continue
		}
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

func TestCreatedResponseContract(t *testing.T) {
	doc := servedDoc(t)
	for _, p := range []string{"/api/forms/{id}/copy", "/api/forms/{id}/versions"} {
		r := doc.Paths[p]["post"].Responses
		if r["201"] == nil || r["200"] != nil {
			t.Fatalf("%s: %v", p, r)
		}
	}
}
