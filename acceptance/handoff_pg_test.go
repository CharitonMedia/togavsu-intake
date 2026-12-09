package acceptance

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	intake "github.com/CharitonMedia/togavsu-intake"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

const phoneConsumerManifest = `id: phone
name: Synthetic Phone Consumer
version: "1.0.0"
author: Chariton Media
license: Same as Togavsu
container:
  image: ghcr.io/example/phone
  digest: sha256:5555555555555555555555555555555555555555555555555555555555555555
  port: 8080
permissions:
  - scope: contracts:call
    reason: Start a synthetic intake lead from a call through the core broker.
consumes:
  - contract: intake.handoff.v1
tabs:
  - id: calls
    title: Calls
    placement: home
    path: /calls
`

func (k *kit) installPhoneConsumer() string {
	k.t.Helper()
	k.Handle("phone", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		k.t.Fatal(err)
	}
	signed, _, err := modulekit.BuildInstallable(priv, map[string][]byte{modulekit.ManifestFile: []byte(phoneConsumerManifest), "migrations/0001_calls.sql": []byte("CREATE TABLE calls (id TEXT PRIMARY KEY);\n")})
	if err != nil {
		k.t.Fatal(err)
	}
	k.TrustKey("Synthetic phone consumer key", pub)
	k.Install(signed)
	k.ApproveAll("phone")
	link := k.Admin.Must(http.StatusCreated, "POST", "/api/v1/modules/contract-links", map[string]string{"contract": "intake.handoff.v1", "consumer_id": "phone", "provider_id": intake.ID})
	return k.str(link, "id")
}

func TestIntake2IPhoneHandoff(t *testing.T) {
	k := installed(t)
	k.firm()
	link := k.installPhoneConsumer()
	bot := k.ModuleClient("phone")
	token := k.ContextFor(coretest.Staff, "phone", "")
	path := "/api/v1/modules/contracts/intake.handoff.v1/start_from_call"
	input := map[string]any{"call_id": "opaque/sample-call", "phone_number": "+15555550123", "contact_id": k.ClientContact, "matter_id": k.Open}
	call := func(id string, in map[string]any, tok string) coretest.Resp {
		return bot.Do("POST", path, map[string]any{"request_id": id, "input": in}, modulekit.ContextHeader, tok)
	}
	first := k.want(call("d210ad4a-3c92-4ed1-9684-8fb164155761", input, token), http.StatusOK)
	result, ok := first.JSON["result"].(map[string]any)
	if !ok || first.JSON["ok"] != true || result["created"] != true || result["phone_number"] != input["phone_number"] {
		t.Fatalf("handoff: %s", first.Body)
	}
	id := result["lead_id"].(string)
	wantPayload := `{"phone":"+15555550123","contact_id":"` + k.ClientContact + `","matter_id":"` + k.Open + `"}`
	var want, got map[string]any
	_ = json.Unmarshal([]byte(wantPayload), &want)
	_ = json.Unmarshal([]byte(k.moduleString(`SELECT payload_json FROM leads WHERE id=$1`, id)), &got)
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("invented lead fields: %v", got)
	}
	same := k.want(call("d210ad4a-3c92-4ed1-9684-8fb164155761", input, token), http.StatusOK)
	sameResult, ok := same.JSON["result"].(map[string]any)
	if !ok || sameResult["created"] != false {
		t.Fatalf("request replay must report created=false: %s", same.Body)
	}
	sameResult["created"] = true
	if !reflect.DeepEqual(result, sameResult) {
		t.Fatal("request replay changed the lead result")
	}
	// New provider process, same database and deployment credentials.
	k.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/intake/disable", nil)
	k.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/intake/enable", nil)
	again := k.want(call("d210ad4a-3c92-4ed1-9684-8fb164155762", input, token), http.StatusOK)
	repeat, ok := again.JSON["result"].(map[string]any)
	if !ok || repeat["lead_id"] != id || repeat["created"] != false {
		t.Fatalf("call replay: %s", again.Body)
	}
	var wg sync.WaitGroup
	replies := make(chan coretest.Resp, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			replies <- call(fmt.Sprintf("d210ad4a-3c92-4ed1-9684-%012d", i), input, token)
		}(i)
	}
	wg.Wait()
	close(replies)
	for r := range replies {
		k.want(r, http.StatusOK)
		if r.JSON["ok"] != true || r.JSON["result"].(map[string]any)["lead_id"] != id {
			t.Fatalf("concurrent replay: %s", r.Body)
		}
	}
	if k.moduleCount(`SELECT count(*) FROM leads WHERE source='phone'`) != 1 {
		t.Fatal("call replay duplicated lead")
	}
	nav := result["navigate"].(map[string]any)
	if nav["module"] != intake.ID || nav["tab"] != "start" || !reflect.DeepEqual(nav["params"], map[string]any{"lead": id}) {
		t.Fatalf("navigation: %v", nav)
	}
	params, _ := json.Marshal(map[string]string{"lead": id, "secret": "drop"})
	target := "/modules/intake/tabs/start"
	q := url.Values{"page": {target}, "params": {string(params)}}
	resolved := k.Staff.Must(http.StatusOK, "GET", "/modules/phone/navigate?"+q.Encode(), nil)
	if resolved.JSON["url"] != target+"?lead="+id {
		t.Fatalf("filtered navigation: %s", resolved.Body)
	}
	// Message params override declared query params; neither source can pass
	// undeclared values into the intake lead tab.
	q.Set("page", target+"?lead=other&secret=drop&matter_id="+k.Open)
	resolved = k.Staff.Must(http.StatusOK, "GET", "/modules/phone/navigate?"+q.Encode(), nil)
	if resolved.JSON["url"] != target+"?lead="+id {
		t.Fatalf("query/message filtering: %s", resolved.Body)
	}
	matterTarget := "/modules/intake/tabs/questionnaires"
	for _, source := range []string{"query", "params"} {
		page := matterTarget
		supplied := map[string]string{"secret": "drop", "lead": id}
		if source == "query" {
			page += "?matter_id=" + k.Open
		} else {
			supplied["matter_id"] = k.Open
		}
		raw, _ := json.Marshal(supplied)
		query := url.Values{"page": {page}, "params": {string(raw)}}
		r := k.Staff.Must(http.StatusOK, "GET", "/modules/phone/navigate?"+query.Encode(), nil)
		if r.JSON["url"] != matterTarget+"?matter_id="+k.Open {
			t.Fatalf("matter navigation (%s): %s", source, r.Body)
		}
	}
	page := k.want(k.do(coretest.Staff, "GET", "/lead?lead="+id, "", nil), http.StatusOK)
	if strings.Contains(page.Body, "Portal access not made.") {
		t.Fatal("deferred handoff portal status shown as failure", page.Body)
	}
	if !strings.Contains(page.Body, id) || !strings.Contains(html.UnescapeString(page.Body), `value="+15555550123"`) {
		t.Fatalf("tab did not open lead: %s", page.Body)
	}
	detail := k.want(k.do(coretest.Staff, "GET", "/api/leads/"+id, "", nil), http.StatusOK)
	if detail.JSON["phone"] != "+15555550123" {
		t.Fatal("agent lead read lost number")
	}
	for _, bad := range []string{"5555550123", "+0123", "+1 5555550123", "+１２３"} {
		r := k.want(call("bad-"+bad, map[string]any{"call_id": "bad", "phone_number": bad}, token), http.StatusOK)
		if r.JSON["ok"] != false || r.JSON["error"].(map[string]any)["code"] != "invalid_input" {
			t.Fatalf("invalid phone accepted: %s", r.Body)
		}
	}
	for _, who := range []string{coretest.ClientRole, coretest.Accountant} {
		tok := k.ContextFor(who, "phone", "")
		r := k.want(call("forbidden-"+who, input, tok), http.StatusOK)
		if r.JSON["ok"] != false || r.JSON["error"].(map[string]any)["code"] != "not_allowed" {
			t.Fatalf("viewer allowed: %s", r.Body)
		}
	}
	k.Wall(k.Open, k.Attorney)
	for _, matter := range []string{k.Open, "", "bad", "019b6968-4600-7001-8000-000000000009"} {
		query := url.Values{"page": {matterTarget + "?matter_id=" + matter}}
		k.Staff.Must(http.StatusForbidden, "GET", "/modules/phone/navigate?"+query.Encode(), nil)
	}
	matterQuery := url.Values{"page": {matterTarget + "?matter_id=" + k.Open}}
	k.Attorney.Must(http.StatusOK, "GET", "/modules/phone/navigate?"+matterQuery.Encode(), nil)
	refused := k.want(call("walled-replay", input, token), http.StatusOK)
	if refused.JSON["ok"] != false || refused.JSON["error"].(map[string]any)["code"] != "not_allowed" {
		t.Fatal("handoff replay disclosed walled lead")
	}
	k.want(k.do(coretest.Staff, "GET", "/lead?lead="+id, "", nil), http.StatusNotFound)
	k.Admin.Must(http.StatusNoContent, "DELETE", "/api/v1/modules/contract-links/"+link, nil)
	k.Staff.Must(http.StatusForbidden, "GET", "/modules/phone/navigate?"+q.Encode(), nil)
	if call("unlinked", input, token).Code < 400 {
		t.Fatal("unlinked contract call accepted")
	}
}
