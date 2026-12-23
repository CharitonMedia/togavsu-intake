package acceptance

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	intake "github.com/CharitonMedia/togavsu-intake"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// API the suite drives. Pages are HTML under /m/intake; /api/ paths are JSON.
// OpenAPI lists each JSON path with the /m/intake prefix.
//
//	POST /api/phone-intake
//	  idempotency_key, first_name, last_name, email, phone (E.164),
//	  practice_area_id, referral_source, situation, emergency, call_notes,
//	  date and time (civil, firm zone), format (in_person, video, telephone),
//	  payment: {method, amount_cents, token}.
//	  method is card, check, cash, waived or pro_bono.
//	  The test processor alone determines card approval or decline.
//	  An amount that is not the consult fee is refused. Omitting it uses the fee.
//	  others: ["Full Name"], contact_id, force.
//	  201 {id, contact_id, matter_id, calendar_event_id, payment_id, portal_status, conflict_hits}
//	  A portal failure adds message "Portal account not made" and retry /api/calls/{id}/portal.
//	  409 {code: ambiguous_contact, contacts:[{id}]} before any write
//	  409 {code: existing_matter, matters:[{id}]} before any write
//	  The same idempotency_key returns the original result and writes nothing new.
//	POST /api/calls/{id}/portal  {email}
//	GET  /api/payment-methods  {card, methods, message}
//	GET  /api/slots?emergency=true|false
//	  {slots:[{starts_at, date, time, format, video_only_day}]}
//	  date is the civil date in the firm time zone.
//	POST /api/matters/{matter_id}/questionnaires  {contact_id, form_id?}
//	POST /api/sends/{id}/autosave  {answers:{field:{value}}}  204
//	POST /api/sends/{id}/answers/{question_id}  {value}
//	POST /api/sends/{id}/submit
//	GET  /api/sends/{id}
//	POST /api/sends/{id}/uploads  multipart file, application/pdf
//	DELETE /api/uploads/{id}
//	POST /api/forms  {title}   POST /api/forms/{id}  {title, definition}
//	GET  /api/forms/{id}/preview?audience=staff|client|public
//	Public, with the core's public CSRF and the step token from the previous response:
//	  GET  /p/intake/start
//	  POST /p/intake/api/public/lead|book|pay
//	  GET  /p/intake/api/public/slots?step_token=

const (
	feeCents       = 15000
	payProcID      = "pay-proc"
	conflictReason = "synthetic-conflict-hit"
)

func (k *kit) firm() {
	k.t.Helper()
	a := k.Admin
	for key, v := range map[string]string{
		"firm.name": "Example Law LLC", "firm.address": "100 Main St, Testville, MO 65000",
		"firm.phone": "+16605550100", "firm.email": "office@example.test",
		"firm.website": "https://example.test", "firm.time_zone": "America/Chicago",
	} {
		a.Must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": v})
	}
	a.Must(http.StatusOK, "PATCH", "/api/v1/users/"+k.Attorney.ID, map[string]any{
		"name": "Jordan Testwell", "bar_number": "00001", "bar_state": "MO",
	})
	k.Attorney.Name = "Jordan Testwell"
}

func (k *kit) setSetting(key, val string) {
	k.t.Helper()
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/modules/"+intake.ID+"/settings", map[string]string{key: val})
}

func (k *kit) setCoreFee(cents int) {
	k.t.Helper()
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.consult_fee_cents", map[string]any{"value": cents})
}

func (k *kit) setFee() {
	k.t.Helper()
	k.setCoreFee(15000)
}

func (k *kit) matters() int { return k.Count(`SELECT count(*) FROM core.matters`) }

func (k *kit) payments() int { return k.Count(`SELECT count(*) FROM core.payments`) }

func (k *kit) events() int { return k.Count(`SELECT count(*) FROM core.calendar_events`) }

// backdateClosed sets a closed matter's opened_on and closed_on. The close API
// records today; the criterion needs a matter opened and closed a set number of
// days ago (the duplicate guard matches either date inside the window).
func (k *kit) backdateClosed(matter, day string) {
	k.t.Helper()
	db, err := sql.Open("pgx", k.DatabaseURL)
	if err != nil {
		k.t.Fatal(err)
	}
	defer db.Close()
	res, err := db.Exec(`UPDATE core.matters SET opened_on = $1, closed_on = $1 WHERE id = $2 AND status = 'closed'`, day, matter)
	if err != nil {
		k.t.Fatal(err)
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		k.t.Fatalf("backdate %s: %d rows", matter, n)
	}
}

func (k *kit) closeMatter(id string) {
	k.t.Helper()
	k.Admin.Must(http.StatusOK, "POST", "/api/v1/matters/"+id+"/close", map[string]any{"reason": "Completed", "acknowledge": true})
}

func (k *kit) person(given, family, email, phone string) string {
	k.t.Helper()
	id, _ := k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": given, "family_name": family,
	}).JSON["id"].(string)
	if email != "" {
		k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{
			"contact_id": id, "label": "Home", "primary": true, "email": email,
		})
	}
	if phone != "" {
		k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{
			"contact_id": id, "label": "Cell", "primary": true, "e164": phone,
		})
	}
	return id
}

func (k *kit) openMatter(name, contact, area string) string {
	k.t.Helper()
	// Match Intake's firm day even between UTC and local midnight. This
	// fixture must represent a matter opened today, not tomorrow at the firm.
	profile := k.Admin.Must(http.StatusOK, "GET", "/api/v1/firm-profile", nil)
	zone, _ := profile.JSON["time_zone"].(string)
	loc, err := time.LoadLocation(zone)
	if err != nil {
		k.t.Fatal(err)
	}
	id, _ := k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
		"name": name, "practice_area_id": area, "billing_type": "hourly",
		"opened_on": time.Now().In(loc).Format(time.DateOnly), "responsible_attorney_user_id": k.Attorney.ID,
	}).JSON["id"].(string)
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": id, "contact_id": contact, "role": "client", "primary": true,
	})
	return id
}

func (k *kit) phone() string {
	return "+1555" + pad7(1000000+k.seq())
}

func pad7(n int) string {
	s := ""
	for i := 0; i < 7; i++ {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func (k *kit) email(tag string) string {
	return tag + "-" + pad7(k.seq()) + "@example.test"
}

type phoneIn struct {
	first, last                                 string
	email, phone, notes, method, contact, token string
	emergency, force                            bool
	date, clock                                 string
	others                                      []string
	key                                         string
}

func (k *kit) phoneBody(in phoneIn) map[string]any {
	k.t.Helper()
	if in.method == "" {
		in.method = "check"
	}
	if in.first == "" {
		in.first = "Avery"
	}
	if in.last == "" {
		in.last = "Sample"
	}
	if in.date == "" || in.clock == "" {
		in.date, in.clock = k.bookable(in.emergency)
	}
	pay := map[string]any{"method": in.method}
	if in.method == "card" {
		pay["amount_cents"] = feeCents
		if in.token != "" {
			pay["token"] = in.token
		}
	}
	body := map[string]any{
		"idempotency_key":  in.key,
		"first_name":       in.first,
		"last_name":        in.last,
		"email":            in.email,
		"phone":            in.phone,
		"practice_area_id": k.PracticeArea,
		"referral_source":  "friend",
		"situation":        "A contract question about a sample agreement.",
		"emergency":        in.emergency,
		"date":             in.date,
		"time":             in.clock,
		"format":           "in_person",
		"payment":          pay,
		"call_notes":       in.notes,
	}
	if in.method == "card" {
		fees := k.want(k.do(coretest.Staff, "GET", "/api/payment-methods", "", nil), 200).JSON["consult_fees"].(map[string]any)
		body["quoted_standard_cents"], body["quoted_emergency_cents"] = fees["standard_cents"], fees["emergency_cents"]
	}
	if len(in.others) > 0 {
		body["others"] = in.others
	}
	if in.contact != "" {
		body["contact_id"] = in.contact
	}
	if in.force {
		body["force"] = true
	}
	return body
}

// bookable is one in-person slot the module is offering right now.
func (k *kit) bookable(emergency bool) (string, string) {
	k.t.Helper()
	for _, s := range k.slots(emergency) {
		if s.Format == "in_person" || s.Format == "" {
			return s.Date, s.Time
		}
	}
	k.t.Fatal("no in-person slots")
	return "", ""
}

func (k *kit) postPhone(who string, in phoneIn) coretest.Resp {
	k.t.Helper()
	if in.key == "" {
		in.key = "itk-" + pad7(k.seq())
	}
	return k.do(who, "POST", "/api/phone-intake", "", k.phoneBody(in), "Idempotency-Key", in.key)
}

// postPhoneDuring delivers queued processor grants while the phone call runs.
func (k *kit) postPhoneDuring(who string, in phoneIn) coretest.Resp {
	k.t.Helper()
	var r coretest.Resp
	k.whileRunning(func() { r = k.postPhone(who, in) })
	return r
}

func (k *kit) whileRunning(fn func()) {
	k.t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	for {
		select {
		case <-done:
			k.DeliverEvents()
			return
		default:
			k.DeliverEvents()
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func (k *kit) conflict(name string) {
	k.t.Helper()
	k.Attorney.Must(http.StatusCreated, "POST", "/api/v1/conflict-records", map[string]any{
		"name": name, "relationship": "other", "scope": "client", "reason": conflictReason,
	})
}

// --- Public flow ---

func (k *kit) enablePublic() {
	k.t.Helper()
	k.setSetting("public_flow_enabled", "true")
	k.setFee()
}

type pub struct {
	k          *kit
	cl         *coretest.Client
	ua         string
	tok        string
	moduleCSRF string
}

func (k *kit) public(ua string) *pub {
	k.t.Helper()
	return &pub{k: k, cl: k.NewClient(), ua: ua}
}

func (p *pub) csrf() string {
	p.k.t.Helper()
	// Cookie Path is /p/intake; ask the jar for a URL under that path.
	u, err := url.Parse(p.k.URL + "/p/intake/start")
	if err != nil {
		p.k.t.Fatal(err)
	}
	for _, c := range p.cl.HTTP.Jar.Cookies(u) {
		if c.Name == modulekit.PublicCSRFCookie {
			return c.Value
		}
	}
	return ""
}

func (p *pub) do(method, path string, body any) coretest.Resp {
	p.k.t.Helper()
	hdr := []string{"User-Agent", p.ua}
	if method != http.MethodGet && method != http.MethodHead {
		hdr = append(hdr, modulekit.PublicCSRFHeader, p.csrf())
	}
	if m, ok := body.(map[string]any); ok {
		cp := map[string]any{}
		for k, v := range m {
			cp[k] = v
		}
		cp["csrf"] = p.moduleCSRF
		body = cp
	}
	res := p.cl.Do(method, path, body, hdr...)
	if csrf, ok := res.JSON["csrf"].(string); ok {
		p.moduleCSRF = csrf
	}
	return res
}

func (p *pub) start() coretest.Resp {
	p.k.t.Helper()
	r := p.k.want(p.do(http.MethodGet, "/p/intake/start", nil), http.StatusOK)
	p.tok = stepToken(r.Body)
	p.moduleCSRF = hiddenValue(r.Body, "module_csrf")
	return r
}

func stepToken(body string) string { return hiddenValue(body, "step_token") }

func hiddenValue(body, name string) string {
	key := `name="` + name + `" value="`
	i := strings.Index(body, key)
	if i < 0 {
		return ""
	}
	rest := body[i+len(key):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func (p *pub) lead(email, phone, given, family string) coretest.Resp {
	p.k.t.Helper()
	r := p.do(http.MethodPost, "/p/intake/api/public/lead", map[string]any{
		"step_token": p.tok, "first_name": given, "last_name": family,
		"email": email, "phone": phone, "consent": true,
		"practice_area_id": p.k.PracticeArea,
		"others":           []string{"Riley Placeholder"},
	})
	if t, _ := r.JSON["step_token"].(string); t != "" {
		p.tok = t
	}
	return r
}

// --- Forms ---

func seedDefinition() map[string]any {
	field := func(id, typ, label string) map[string]any {
		return map[string]any{"id": id, "type": typ, "label": label}
	}
	return map[string]any{
		"title": "General firm intake",
		"definition": map[string]any{
			"tracks": []any{map[string]any{
				"id": "general", "title": "General",
				"screens": []any{
					map[string]any{"id": "about", "title": "About you", "fields": []any{
						field("given_name", "text", "First name"),
						field("family_name", "text", "Last name"),
					}},
					map[string]any{"id": "contact", "title": "Contact details", "fields": []any{
						field("email", "email", "Email"),
						field("phone", "tel", "Phone"),
					}},
					map[string]any{"id": "others", "title": "Other people involved", "fields": []any{
						field("other_name", "text", "Other people involved, for the conflict check"),
					}},
					map[string]any{"id": "story", "title": "What happened", "fields": []any{
						field("what_happened", "textarea", "What happened and when"),
						field("ssn", "masked", "Social security number"),
					}},
					map[string]any{"id": "dates", "title": "Deadlines", "fields": []any{
						field("deadline", "date", "Deadlines and court dates you know of"),
					}},
					map[string]any{"id": "docs", "title": "Documents", "fields": []any{
						field("papers", "file", "Documents you have"),
					}},
					map[string]any{"id": "heard", "title": "How you heard about us", "fields": []any{
						field("referral", "text", "How you heard about us"),
					}},
					map[string]any{"id": "consent", "title": "Consent", "fields": []any{
						field("consent", "boolean", "Consent"),
					}},
				},
			}},
		},
	}
}

func (k *kit) maskedDef() map[string]any {
	d := seedDefinition()
	def := d["definition"].(map[string]any)
	tracks := def["tracks"].([]any)
	track := tracks[0].(map[string]any)
	screens := track["screens"].([]any)
	for _, raw := range screens {
		sc := raw.(map[string]any)
		fields := sc["fields"].([]any)
		for _, fraw := range fields {
			f := fraw.(map[string]any)
			if f["id"] == "ssn" {
				f["secret_key"] = "intake_mask"
			}
		}
	}
	d["disqualifiers"] = []any{map[string]any{
		"field_id": "what_happened", "op": "eq", "value": "bankruptcy", "message": "Flag for staff",
	}}
	return d
}

func (k *kit) createForm() string {
	k.t.Helper()
	r := k.want(k.do(coretest.Admin, "POST", "/api/forms", "", map[string]any{
		"title": "General firm intake",
	}), http.StatusCreated)
	return k.str(r, "id")
}

func (k *kit) sendForm(formID, matter, contact string) string {
	k.t.Helper()
	body := map[string]any{"contact_id": contact}
	if formID != "" {
		body["form_id"] = formID
	}
	r := k.want(k.do(coretest.Attorney, "POST", "/api/matters/"+matter+"/questionnaires", matter, body), http.StatusCreated)
	return k.str(r, "id")
}

func (k *kit) saveAnswer(who, send, matter, field string, value any, hdr ...string) coretest.Resp {
	k.t.Helper()
	return k.do(who, "POST", "/api/sends/"+send+"/autosave", matter, map[string]any{
		"answers": map[string]any{field: map[string]any{"value": value}},
	}, hdr...)
}

func (k *kit) editAnswer(who, send, matter, field string, value any) coretest.Resp {
	k.t.Helper()
	return k.do(who, "POST", "/api/sends/"+send+"/answers/"+field, matter, map[string]any{"value": value})
}

// --- Payment processor fixture ---

type payCtl struct {
	authorizeFault atomic.Value // optional malformed/oversize provider response
	recoverPending atomic.Bool
	recoverMissing atomic.Bool
	mu             sync.Mutex
	processor      *coretest.Processor
	reference      string
	grants         int
	lastCode       int
	lastBody       string
}

type payProc struct {
	core       string
	token      string
	ctl        *payCtl
	deployment coretest.Module
}

func (p *payProc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/recover" && (p.ctl.recoverPending.Load() || p.ctl.recoverMissing.Load()) {
		sender, raw, err := coretest.ReadDelivery(p.deployment, r)
		var in struct {
			IntentID string `json:"intent_id"`
		}
		if err != nil || sender != "intake" || json.Unmarshal(raw, &in) != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if p.ctl.recoverMissing.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(modulekit.ProcessorPaymentResult{IntentID: in.IntentID, AmountCents: modulekit.Cents(feeCents), Destination: "operating", Status: "pending"})
		return
	}
	if r.URL.Path == "/authorize" || r.URL.Path == "/recover" {
		rec := httptest.NewRecorder()
		p.ctl.processor.Handler(p.deployment).ServeHTTP(rec, r)
		var result modulekit.ProcessorPaymentResult
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err == nil && result.Status == "approved" {
			p.ctl.mu.Lock()
			p.ctl.reference = result.ReferenceNumber
			p.ctl.mu.Unlock()
		}
		if fault, _ := p.ctl.authorizeFault.Load().(string); r.URL.Path == "/authorize" && fault != "" {
			w.Header().Set("Content-Type", "application/json")
			if fault == "invalid" {
				result.IntentID = "synthetic-wrong-intent"
				_ = json.NewEncoder(w).Encode(result)
			} else {
				// The test reads the existing core contract size setting.
				_, _ = w.Write([]byte(fault))
			}
			return
		}
		for key, values := range rec.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		return
	}
	sender, raw, err := coretest.ReadDelivery(p.deployment, r)
	if err != nil || sender != "core" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.URL.Path != "/events" && r.URL.Path != "/events/" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	if body["type"] != "payment.processor_authorized" && body["action"] != "payment.processor_authorized" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	auth, _ := body["processor_authorization"].(map[string]any)
	grant := r.Header.Get("X-Togavsu-Task-Authorization")
	p.ctl.mu.Lock()
	p.ctl.grants++
	reference := p.ctl.reference
	p.ctl.mu.Unlock()
	if reference == "" || auth == nil || grant == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	code, text := p.create(grant, auth, reference)
	p.ctl.mu.Lock()
	p.ctl.lastCode = code
	p.ctl.lastBody = text
	p.ctl.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (p *payProc) create(grant string, auth map[string]any, reference string) (int, string) {
	target, err := url.Parse(p.core)
	if err != nil || (target.Hostname() != "127.0.0.1" && target.Hostname() != "localhost") {
		return 0, "synthetic processor requires localhost"
	}

	cents := 0
	switch n := auth["amount_cents"].(type) {
	case float64:
		cents = int(n)
	case int:
		cents = n
	}
	raw, _ := json.Marshal(map[string]any{
		"contact_id": auth["contact_id"], "matter_id": auth["matter_id"],
		"amount_cents": cents, "destination": auth["destination"],
		"method": "card", "reference_number": reference, "status": "completed",
	})
	req, err := http.NewRequest(http.MethodPost, p.core+"/api/v1/payments", bytes.NewReader(raw))
	if err != nil {
		return 0, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("X-Togavsu-Task-Authorization", grant)
	req.Header.Set("Idempotency-Key", "record-"+auth["payment_id"].(string))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

const payProcManifest = `id: pay-proc
name: Synthetic Processor
version: "1.0.0"
author: Chariton Media
license: Same as Togavsu
container:
  image: ghcr.io/example/pay-proc
  digest: sha256:4444444444444444444444444444444444444444444444444444444444444444
  port: 8080
  events: /events
permissions:
  - scope: payments:write
    reason: Record an approved card as a core payment during intake tests.
  - scope: events:read
    reason: Receive payment.processor_authorized grants.
  - scope: contracts:provide
    reason: Serve the core kit synthetic processor authorization and recovery.
provides:
  - contract: processor.payment.v1
    operations:
      - name: authorize
        path: /authorize
      - name: recover
        path: /recover
payment_processor:
  destinations: [operating]
events:
  - payment.processor_authorized
`

const payProcMigration = `CREATE TABLE seen (
  id TEXT PRIMARY KEY,
  note TEXT NOT NULL DEFAULT ''
);
`

// installProcessor registers and installs the fixture payment processor.
func (k *kit) installProcessor(ctl *payCtl) {
	k.t.Helper()
	ctl.processor = coretest.NewProcessor()
	k.Serve(payProcID, func(m coretest.Module) http.Handler {
		return &payProc{core: m.CoreURL, token: m.Token, ctl: ctl, deployment: m}
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		k.t.Fatal(err)
	}
	files := map[string][]byte{
		modulekit.ManifestFile:     []byte(payProcManifest),
		"migrations/0001_seen.sql": []byte(payProcMigration),
	}
	signed, _, err := modulekit.BuildInstallable(priv, files)
	if err != nil {
		k.t.Fatal(err)
	}
	k.TrustKey("Intake processor test key", pub)
	k.Install(signed)
	k.ApproveAll(payProcID)
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/modules/contract-links", map[string]string{"contract": modulekit.ProcessorPaymentContract, "consumer_id": intake.ID, "provider_id": payProcID})
}

func (k *kit) cardPayments(matter string) int {
	k.t.Helper()
	return k.Count(`SELECT count(*) FROM core.payments WHERE matter_id = $1 AND method = 'card' AND source = $2 AND amount_cents = $3`,
		matter, payProcID, feeCents)
}

func chicago() *time.Location {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		panic(err)
	}
	return loc
}

// Re-request a declined optional permission using the core's signed update flow.
func (k *kit) reapprove() {
	k.t.Helper()
	f := shipped(k.t)
	f[modulekit.ManifestFile] = []byte(strings.Replace(string(f[modulekit.ManifestFile]), `version: "`+intake.Version+`"`, `version: "99.0.0"`, 1))
	signed, _, err := modulekit.BuildInstallable(k.priv, f)
	if err != nil {
		k.t.Fatal(err)
	}
	k.want(k.TryUpdate(intake.ID, signed), http.StatusAccepted)
	k.want(k.decide(), http.StatusOK)
}

func fakeCardToken(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}
