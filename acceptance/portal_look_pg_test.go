package acceptance

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The questionnaire inside the portal looks like the page the client just booked on, and it
// only speaks of required questions when it has some.
func TestPortalQuestionnaireLook(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setSetting("client_page_color", "#123abc")
	send := k.sendForm(k.createForm(), k.Open, k.ClientContact)
	for _, path := range []string{"/client/questionnaire", "/client/questionnaire?send_id=" + send} {
		page := browserGet(t, k, coretest.ClientRole, path, "")
		if !strings.Contains(page, `<body class="in-portal" style="--firm:#123abc">`) || strings.Contains(page, "/static/style.css") {
			t.Fatalf("%s does not have the client pages' look:\n%s", path, page[strings.Index(page, "</head>"):])
		}
	}
	page := browserGet(t, k, coretest.ClientRole, "/client/questionnaire?send_id="+send, "")
	if strings.Contains(page, "Questions marked (required)") != strings.Contains(page, " (required)</label>") {
		t.Fatalf("the page speaks of required questions it does not have:\n%s", page[strings.Index(page, "</head>"):])
	}
}
