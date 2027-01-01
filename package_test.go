package intake

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func manifest(t *testing.T) string {
	t.Helper()
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := files["togavsu-module.yaml"]
	if !ok {
		t.Fatal("no togavsu-module.yaml in the package")
	}
	return string(m)
}

func TestPackageFiles(t *testing.T) {
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	want := "migrations/0001_forms.sql migrations/0002_sends_answers.sql migrations/0003_intake_flow.sql migrations/0004_views.sql migrations/0005_workflow_claims.sql migrations/0006_card_intents.sql migrations/0007_card_retries.sql migrations/0008_public_continuations.sql migrations/0009_card_rejections.sql migrations/0010_phone_handoffs.sql migrations/0011_calendar_requests.sql migrations/0012_calendar_video_ownership.sql migrations/0013_direct_video_links.sql migrations/0014_retry_requests.sql migrations/0015_retry_identity.sql migrations/0016_workflow_adoptions.sql migrations/0017_core_lawpay.sql migrations/0018_questionnaire_delivery.sql migrations/0019_form_requests.sql migrations/0020_booking_followup.sql migrations/0021_portal_invitation_mail.sql migrations/0022_payment_and_confirmation_recovery.sql migrations/0023_identifier_copy.sql migrations/0024_adoption_attempts.sql migrations/0025_request_adoption_attempts.sql migrations/0026_unfinished_intakes.sql migrations/0027_details_requests.sql migrations/0028_questionnaire_history.sql migrations/0029_public_preview.sql migrations/0030_upload_parts.sql migrations/0031_online_forms.sql migrations/0032_client_words.sql migrations/0033_online_choices.sql migrations/0034_case_reviews.sql migrations/0035_same_day_requests.sql migrations/0036_review_area_details.sql migrations/0037_password_links.sql migrations/0038_review_area_help.sql pending.yaml togavsu-module.yaml"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("package files:\n%s\nwant\n%s", got, want)
	}
}

func TestManifestShape(t *testing.T) {
	m := manifest(t)
	for _, want := range []string{"id: intake\n", `version: "` + Version + `"`, "author: Chariton Media", "license: Same as Togavsu", "price: Free",
		"homepage: https://github.com/CharitonMedia/togavsu-intake", "events: /events"} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest lacks %q", want)
		}
	}
	if n := strings.Count(m, "  - scope: "); n != 31 {
		t.Errorf("%d scopes, want 31", n)
	}
	if n := strings.Count(m, "required: false"); n != 10 {
		t.Errorf("%d optional scopes, want 10", n)
	}
	for _, k := range []string{"situation_length", "public_rate_per_minute", "terms_version", "video_day_title"} {
		if !strings.Contains(m, "key: "+k) {
			t.Errorf("setting %s missing", k)
		}
	}
	if !strings.Contains(m, "heading: Intake") {
		t.Error("help heading")
	}
	if !strings.Contains(m, "/api/phone-intake") || !strings.Contains(m, "openapi.json") {
		t.Error("help does not name the agent endpoints")
	}
}

func TestManifestPathsServed(t *testing.T) {
	m := manifest(t)
	h := New(Config{}).Handler()
	public := map[string]bool{}
	for _, match := range regexp.MustCompile(`(?m)^\s+- path: (/\S*)$`).FindAllStringSubmatch(m, -1) {
		public[match[1]] = true
	}
	for _, match := range regexp.MustCompile(`(?m)^\s+(?:path|events): (/\S*)$`).FindAllStringSubmatch(m, -1) {
		p := match[1]
		method := http.MethodGet
		if p == "/events" || strings.HasPrefix(p, "/contracts/") {
			method = http.MethodPost
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, p, nil))
		if rec.Code == http.StatusNotFound {
			t.Errorf("%s %s = 404", method, p)
		}
		if public[p] {
			if method == http.MethodGet && rec.Code >= 500 {
				t.Errorf("public %s = %d", p, rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s = %d, want 401", method, p, rec.Code)
		}
	}
}

func TestMigrationRules(t *testing.T) {
	files, _ := Files()
	coreFK := regexp.MustCompile(`REFERENCES core\.[a-z_]+ \(id\)( ON DELETE [A-Z ]+)?`)
	for name, b := range files {
		if !strings.HasPrefix(name, "migrations/") {
			continue
		}
		var stmts []string
		for _, line := range strings.Split(string(b), "\n") {
			if i := strings.Index(line, "--"); i >= 0 {
				line = line[:i]
			}
			stmts = append(stmts, line)
		}
		for _, st := range strings.Split(strings.Join(stmts, "\n"), ";") {
			st = strings.TrimSpace(st)
			if st == "" {
				continue
			}
			if !regexp.MustCompile(`^CREATE (TABLE|INDEX|UNIQUE INDEX|VIEW) `).MatchString(st) {
				t.Errorf("%s: statement %q", name, st[:min(40, len(st))])
			}
		}
		for _, fk := range coreFK.FindAllStringSubmatch(string(b), -1) {
			if fk[1] != " ON DELETE RESTRICT" {
				t.Errorf("%s: %s", name, fk[0])
			}
		}
	}
}
