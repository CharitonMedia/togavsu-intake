package intake

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// The core API client. Every call carries the module token. A call a viewer triggers
// also carries that viewer's context token, so the core answers exactly what the viewer
// may see. Public-flow calls forward X-Togavsu-Public-Step when the core sent one, so
// the core limits those calls to public_operations.

const contextHeader = "X-Togavsu-Context-Token"

type ctxKey int

var publicStepKey = ctxKey(one)

// withPublicStep stores the core's X-Togavsu-Public-Step so outbound core calls from a
// public page keep the public_operations gate (CORE-32).
func withPublicStep(ctx context.Context, step string) context.Context {
	step = strings.TrimSpace(step)
	if step == "" {
		return ctx
	}
	return context.WithValue(ctx, publicStepKey, step)
}

func publicStepOf(ctx context.Context) string {
	v, _ := ctx.Value(publicStepKey).(string)
	return strings.TrimSpace(v)
}

// coreError is a non-success answer from the core, with its Problem code.
type coreError struct {
	Details map[string]any
	// Field is the request field a validation error names.
	Field  string
	Status int
	Code   string
	Detail string
	Path   string
}

func (e *coreError) Error() string {
	return fmt.Sprintf("core %s: %d %s %s", e.Path, e.Status, e.Code, e.Detail)
}

func isStatus(err error, status int) bool {
	var ce *coreError
	return errors.As(err, &ce) && ce.Status == status
}

func isCode(err error, code string) bool {
	var ce *coreError
	return errors.As(err, &ce) && ce.Code == code
}

func readProblem(resp *http.Response, path string) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, int64(mbBytes)))
	var p struct {
		Details map[string]any `json:"details"`
		Code    string         `json:"code"`
		Detail  string         `json:"detail"`
		Field   string         `json:"field"`
		Message string         `json:"message"`
		Error   string         `json:"error"` // the core's payment routes
	}
	_ = json.Unmarshal(raw, &p)
	detail := p.Detail
	if detail == "" {
		detail = p.Message
	}
	if detail == "" {
		detail = p.Error
	}
	return &coreError{Status: resp.StatusCode, Code: p.Code, Detail: detail, Path: path, Details: p.Details, Field: p.Field}
}

// proBonoMarkerOff reports whether the core refused a matter's pro_bono field because
// the firm turned the Pro bono marker off: a validation error that names the field.
func proBonoMarkerOff(err error) bool {
	var ce *coreError
	return errors.As(err, &ce) && ce.Status == http.StatusBadRequest && ce.Code == "validation" && ce.Field == "pro_bono"
}

func success(code int) bool { return code >= http.StatusOK && code < http.StatusMultipleChoices }

func newID() string {
	b := make([]byte, idempotencyKeyBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// request sends one call to the core and returns the open response on success.
// hdr may set Idempotency-Key; otherwise a fresh key is sent on writes.
func (s *Server) request(ctx context.Context, method, path, tok string, hdr map[string]string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.c.Core, "/")+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.c.Token)
	if tok != "" {
		req.Header.Set(contextHeader, tok)
	}
	if step := publicStepOf(ctx); step != "" {
		req.Header.Set(modulekit.PublicStepHeader, step)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if method != http.MethodGet && method != http.MethodHead && req.Header.Get("Idempotency-Key") == "" {
		req.Header.Set("Idempotency-Key", newID())
	}
	resp, err := s.c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if !success(resp.StatusCode) {
		defer resp.Body.Close()
		return nil, readProblem(resp, path)
	}
	return resp, nil
}

func (s *Server) call(ctx context.Context, method, path, tok string, body, out any) error {
	return s.callHdr(ctx, method, path, tok, nil, body, out)
}

func (s *Server) callHdr(ctx context.Context, method, path, tok string, hdr map[string]string, body, out any) error {
	var rd io.Reader
	h := map[string]string{}
	for k, v := range hdr {
		h[k] = v
	}
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
		if h["Content-Type"] == "" {
			h["Content-Type"] = "application/json"
		}
	}
	resp, err := s.request(ctx, method, path, tok, h, rd)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (s *Server) callIdem(ctx context.Context, method, path, tok, idem string, body, out any) error {
	hdr := map[string]string{}
	if idem != "" {
		// Persist before HTTP, including failed/lost responses. No database
		// transaction or connection spans the core call.
		saved, err := s.fixedRequest(ctx, method, path, tok, idem, body)
		if err != nil {
			return err
		}
		body = saved
		hdr["Idempotency-Key"] = idem
	}
	return s.callHdr(ctx, method, path, tok, hdr, body, out)
}

type pageInfo struct {
	NextCursor *string `json:"next_cursor"`
}

func listAll[T any](ctx context.Context, s *Server, path string, q url.Values, tok string) ([]T, error) {
	if q == nil {
		q = url.Values{}
	}
	var out []T
	for {
		var pg struct {
			Data []T      `json:"data"`
			Page pageInfo `json:"page"`
		}
		if err := s.call(ctx, http.MethodGet, path+"?"+q.Encode(), tok, nil, &pg); err != nil {
			return nil, err
		}
		out = append(out, pg.Data...)
		if pg.Page.NextCursor == nil || *pg.Page.NextCursor == "" {
			return out, nil
		}
		q.Set("cursor", *pg.Page.NextCursor)
	}
}

type coreContact struct {
	ID         string `json:"id"`
	GivenName  string `json:"given_name"`
	FamilyName string `json:"family_name"`
	FullName   string `json:"full_name"`
	Archived   bool   `json:"archived"`
	// What the contact shares with a caller, set by matchContacts.
	SameEmail bool `json:"-"`
	SamePhone bool `json:"-"`
}

func (c coreContact) label() string {
	if c.FullName != "" {
		return c.FullName
	}
	return strings.TrimSpace(c.GivenName + " " + c.FamilyName)
}

type coreMatter struct {
	ID             string `json:"id"`
	Number         string `json:"number"`
	Name           string `json:"name"`
	PracticeAreaID string `json:"practice_area_id"`
	Status         string `json:"status"`
	OpenedOn       string `json:"opened_on"`
	ClosedOn       string `json:"closed_on"`
}

type coreParty struct {
	ID        string `json:"id"`
	MatterID  string `json:"matter_id"`
	ContactID string `json:"contact_id"`
	Role      string `json:"role"`
}

type coreEvent struct {
	Video    *modulekit.CalendarVideo `json:"video,omitempty"`
	ID       string                   `json:"id"`
	Title    string                   `json:"title"`
	StartsAt string                   `json:"starts_at"`
	EndsAt   string                   `json:"ends_at"`
	AllDay   bool                     `json:"all_day"`
	MatterID string                   `json:"matter_id"`
}

type corePayment struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Method      string `json:"method"`
	AmountCents int    `json:"amount_cents"`
	Reference   string `json:"reference_number"`
}

type firmProfile struct {
	Phone        string `json:"phone"`
	Email        string `json:"email"`
	ClientPortal struct {
		Header string `json:"client_header"`
	} `json:"client_portal"`
	Address  string `json:"address"`
	TimeZone string `json:"time_zone"`
	Name     string `json:"name"`
}

type practiceArea struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// withoutPublicStep drops the public-page credential so a call can use the module's full
// install scopes. Module settings and firm profile are not public_operations; the public
// flow still needs them for fees, terms and the firm zone.
func withoutPublicStep(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicStepKey, "")
}

func (s *Server) settings(ctx context.Context) (map[string]string, error) {
	poll, _ := ctx.Value(pollSettingsKey{}).(*pollSettings)
	if poll != nil {
		poll.mu.Lock()
		defer poll.mu.Unlock()
		if poll.values != nil && s.now().Sub(poll.at) < durationMinutes(one) {
			return poll.values, nil
		}
	}
	ctx = withoutPublicStep(ctx)
	var rows []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/modules/"+ID+"/settings", "", nil, &rows); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Key] = r.Value
	}
	if poll != nil {
		poll.at, poll.values = s.now(), out
	}
	return out, nil
}

func (s *Server) intSetting(ctx context.Context, key string) (int, error) {
	st, err := s.settings(ctx)
	if err != nil {
		return zero, err
	}
	v, ok := st[key]
	if !ok || strings.TrimSpace(v) == "" {
		return zero, fmt.Errorf("intake: setting %s is not set", key)
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return zero, fmt.Errorf("intake: setting %s is not a whole number", key)
	}
	return n, nil
}

func (s *Server) boolSetting(ctx context.Context, key string) (bool, error) {
	st, err := s.settings(ctx)
	if err != nil {
		return false, err
	}
	v := strings.TrimSpace(strings.ToLower(st[key]))
	switch v {
	case "true", "1", "yes", "on":
		return true, nil
	case "false", "0", "no", "off", "":
		return false, nil
	default:
		return false, fmt.Errorf("intake: setting %s is not a boolean", key)
	}
}

// firmZone is the firm's time zone, read once a request.
func (s *Server) firmZone(ctx context.Context, tok string) (string, error) {
	poll, _ := ctx.Value(pollSettingsKey{}).(*pollSettings)
	if poll == nil {
		return s.readFirmZone(ctx, tok)
	}
	return poll.zone.get(s.now(), func() (string, error) { return s.readFirmZone(ctx, tok) })
}

func (s *Server) readFirmZone(ctx context.Context, tok string) (string, error) {
	ctx = withoutPublicStep(ctx)
	var f firmProfile
	if err := s.call(ctx, http.MethodGet, "/api/v1/firm-profile", tok, nil, &f); err == nil {
		if z := strings.TrimSpace(f.TimeZone); z != "" {
			return z, nil
		}
	}
	// Public pages call as the service principal; fall back to the firm setting row.
	var row struct {
		Value string `json:"value"`
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/settings/firm.time_zone", tok, nil, &row); err != nil {
		return "", err
	}
	if strings.TrimSpace(row.Value) == "" {
		return "", errors.New("intake: the firm has no time zone")
	}
	return row.Value, nil
}

func (s *Server) practiceAreas(ctx context.Context, tok string) ([]practiceArea, error) {
	return listAll[practiceArea](ctx, s, "/api/v1/practice-areas", nil, tok)
}

func (s *Server) activeStaffPracticeAreas(ctx context.Context, tok string) ([]practiceArea, error) {
	areas, err := listAll[practiceArea](ctx, s, "/api/v1/practice-areas", url.Values{"active": {"true"}}, tok)
	active := []practiceArea{}
	for _, area := range areas {
		if area.Active {
			active = append(active, area)
		}
	}
	return active, err
}

func (s *Server) listContactsByEmail(ctx context.Context, tok, email string) ([]coreContact, error) {
	q := url.Values{"email": {email}}
	return listAll[coreContact](ctx, s, "/api/v1/contacts", q, tok)
}

func (s *Server) listContactsByPhone(ctx context.Context, tok, phone string) ([]coreContact, error) {
	q := url.Values{"phone": {phone}}
	return listAll[coreContact](ctx, s, "/api/v1/contacts", q, tok)
}

func (s *Server) createContact(ctx context.Context, tok, idem, given, family string, dob ...string) (coreContact, error) {
	var c coreContact
	body := map[string]any{"kind": "person", "given_name": given, "family_name": family, "source": "intake"}
	if len(dob) > zero && dob[zero] != "" {
		body["date_of_birth"] = dob[zero]
	}
	err := s.callIdem(ctx, http.MethodPost, "/api/v1/contacts", tok, idem, body, &c)
	return c, err
}

func (s *Server) createPhone(ctx context.Context, tok, idem, contactID, e164 string) error {
	return s.callIdem(ctx, http.MethodPost, "/api/v1/contact-phones", tok, idem, map[string]any{
		"contact_id": contactID, "e164": e164, "primary": true, "label": "mobile",
	}, nil)
}

func (s *Server) createEmail(ctx context.Context, tok, idem, contactID, email string) error {
	return s.callIdem(ctx, http.MethodPost, "/api/v1/contact-emails", tok, idem, map[string]any{
		"contact_id": contactID, "email": email, "primary": true, "label": "personal",
	}, nil)
}

func (s *Server) createMatter(ctx context.Context, tok, idem, name, areaID, opened string) (coreMatter, error) {
	billing, err := s.defaultBillingType(ctx, areaID)
	if err != nil {
		return coreMatter{}, err
	}
	var m coreMatter
	err = s.callIdem(ctx, http.MethodPost, "/api/v1/matters", tok, idem, map[string]any{
		"name": name, "practice_area_id": areaID, "status": "open", "opened_on": opened, "billing_type": billing,
	}, &m)
	return m, err
}

func (s *Server) createParty(ctx context.Context, tok, idem, matterID, contactID string) error {
	return s.callIdem(ctx, http.MethodPost, "/api/v1/matter-parties", tok, idem, map[string]any{
		"matter_id": matterID, "contact_id": contactID, "role": "client", "primary": true,
	}, nil)
}

func (s *Server) listMatters(ctx context.Context, tok, areaID string) ([]coreMatter, error) {
	q := url.Values{}
	if areaID != "" {
		q.Set("practice_area_id", areaID)
	}
	return listAll[coreMatter](ctx, s, "/api/v1/matters", q, tok)
}

func (s *Server) listParties(ctx context.Context, tok, matterID string) ([]coreParty, error) {
	q := url.Values{"matter_id": {matterID}}
	return listAll[coreParty](ctx, s, "/api/v1/matter-parties", q, tok)
}

func (s *Server) createPayment(ctx context.Context, tok, idem string, body map[string]any) (corePayment, error) {
	var p corePayment
	err := s.callIdem(ctx, http.MethodPost, "/api/v1/payments", tok, idem, body, &p)
	return p, err
}

func (s *Server) createCalendarEvent(ctx context.Context, tok, idem string, body map[string]any) (coreEvent, error) {
	var ev coreEvent
	err := s.callIdem(ctx, http.MethodPost, "/api/v1/calendar-events", tok, idem, body, &ev)
	return ev, err
}

func (s *Server) listCalendarEvents(ctx context.Context, tok, from, to string) ([]coreEvent, error) {
	q := url.Values{"from_time": {from}, "to_time": {to}}
	return listAll[coreEvent](ctx, s, "/api/v1/calendar-events", q, tok)
}

// calendarBusy is every event the firm has in the range, whoever is on it, as bare
// intervals. The core builds its per-person busy view from the same events, so asking for
// each person's as well found nothing more and, in a firm of any size, used up the
// calendar reads the core allows a module in a minute.
func (s *Server) calendarBusy(ctx context.Context, from, to string) ([]coreEvent, error) {
	return listAll[coreEvent](withoutPublicStep(ctx), s, "/api/v1/calendar-events", url.Values{"view": {"occupancy"}, "from_time": {from}, "to_time": {to}}, "")
}

func (s *Server) previewDates(ctx context.Context, tok string, body map[string]any) ([]string, error) {
	var out struct {
		Dates []struct {
			Date string `json:"date"`
		} `json:"dates"`
	}
	if err := s.call(ctx, http.MethodPost, "/api/v1/calendar/available-dates", tok, body, &out); err != nil {
		return nil, err
	}
	var dates []string
	for _, d := range out.Dates {
		if d.Date != "" {
			dates = append(dates, d.Date)
		}
	}
	return dates, nil
}

func (s *Server) createNote(ctx context.Context, tok, idem, matterID, title, body string) error {
	return s.callIdem(ctx, http.MethodPost, "/api/v1/notes", tok, idem, map[string]any{
		"matter_id": matterID, "title": title, "body": body,
	}, nil)
}

func (s *Server) writeEvent(ctx context.Context, tok, idem, action, matterID, summary string) error {
	body := map[string]any{"action": action, "record_type": "matter", "record_id": matterID,
		"matter_id": matterID, "summary": summary, "client_visible": false}
	if matterID == "" {
		body["record_type"] = "module"
		body["record_id"] = ID
		delete(body, "matter_id")
	}
	var out map[string]any
	if err := s.callIdem(ctx, http.MethodPost, "/api/v1/events", tok, idem, body, &out); err != nil {
		return err
	}
	if str(out, "action") != action {
		return fmt.Errorf("createEvent returned action %q, want %q (%v)", str(out, "action"), action, out)
	}
	return nil
}

func (s *Server) runConflictCheck(ctx context.Context, tok, matterID string, names []string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := s.call(ctx, http.MethodPost, "/api/v1/matters/"+url.PathEscape(matterID)+"/conflict-checks", tok, map[string]any{"names": names}, &raw)
	return raw, err
}

func (s *Server) createConflictRecord(ctx context.Context, tok, idem, name, matterID string) error {
	body := map[string]any{"name": name, "source": "intake", "relationship": "other", "scope": "matter"}
	if matterID != "" {
		body["matter_id"] = matterID
	}
	return s.callIdem(ctx, http.MethodPost, "/api/v1/conflict-records", tok, idem, body, nil)
}

// staffPortal gives a client their portal account as the staff member whose work needs it,
// and says how it stands after. The core reads a staff request for someone who has an
// account as "set a new temporary password": it ends their sessions and emails them. So an
// account that is there is left exactly as it is, turned off or not, and a check that fails
// makes nothing.
func (s *Server) staffPortal(ctx context.Context, tok, idem, contactID, email string) (string, error) {
	// Two requests at once for one new client would both find no account.
	s.portal.Lock()
	defer s.portal.Unlock()
	var have struct {
		Active bool `json:"active"`
	}
	err := s.call(ctx, http.MethodGet, "/api/v1/client-access?contact_id="+url.QueryEscape(contactID), tok, nil, &have)
	if err == nil && !have.Active {
		return portalOff, nil
	}
	if err == nil {
		return portalExisting, nil
	}
	if !isStatus(err, http.StatusNotFound) {
		return portalNotMade, err
	}
	err = s.callIdem(ctx, http.MethodPost, "/api/v1/client-access", tok, idem, map[string]any{
		"contact_id": contactID, "email": email,
	}, nil)
	if err != nil {
		return portalNotMade, err
	}
	return portalMade, nil
}

func (s *Server) notifyAdmins(ctx context.Context, title, link string) error {
	return s.call(ctx, http.MethodPost, "/api/v1/notifications", "", map[string]any{
		"kind": ID + ".payment_outage", "title": title, "link": link, "recipient_roles": []string{"admin"},
	}, nil)
}

func (s *Server) meetingLink(ctx context.Context, tok string, body map[string]any) (string, error) {
	var out struct {
		OK     bool `json:"ok"`
		Result struct {
			JoinURL string `json:"join_url"`
		} `json:"result"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	requestID, _ := body["calendar_event_id"].(string)
	err := s.call(withoutPublicStep(ctx), http.MethodPost, "/api/v1/modules/contracts/meetings.provider.v1/create_meeting_link", tok, map[string]any{"request_id": requestID, "input": body}, &out)
	if err != nil {
		return "", err
	}
	if !out.OK {
		return "", unprocessable(out.Error.Message, map[string]any{"contract_code": out.Error.Code})
	}
	return out.Result.JoinURL, nil
}

func (s *Server) meetingsLinked(ctx context.Context) (bool, error) {
	ids, err := listAll[string](withoutPublicStep(ctx), s, "/api/v1/modules/contracts/meetings.provider.v1/providers", nil, "")
	var refusal *coreError
	// A definite broker refusal means intake cannot use a direct provider.
	// Keep transport, server and unknown errors retryable, as for card calls.
	if errors.As(err, &refusal) && terminalCardRefusal(refusal) {
		return false, nil
	}
	return len(ids) > zero, err
}

// Only the core's admin-approved contract links select a processor.
const processorContract = modulekit.ProcessorPaymentContract

func (s *Server) processorLinked(ctx context.Context) (string, bool) {
	ids, err := listAll[string](withoutPublicStep(ctx), s, "/api/v1/modules/contracts/"+processorContract+"/providers", nil, "")
	if err != nil || len(ids) == zero {
		return "", false
	}
	return ids[zero], true
}

func (s *Server) stageUpload(ctx context.Context, tok, name, mediaType, matterID string, data []byte) (string, error) {
	sum := sha256.Sum256(data)
	body := map[string]any{"file_name": name, "size_bytes": len(data), "sha256": hex.EncodeToString(sum[:]), "media_type": mediaType}
	if matterID != "" {
		body["matter_id"] = matterID
	}
	var up struct {
		ID         string `json:"id"`
		ChunkBytes int    `json:"chunk_size_bytes"`
	}
	if err := s.call(ctx, http.MethodPost, "/api/v1/file-uploads", tok, body, &up); err != nil {
		return "", err
	}
	chunk := up.ChunkBytes
	if chunk < one {
		chunk = len(data)
	}
	if chunk < one {
		chunk = one
	}
	for off := zero; off < len(data) || (off == zero && len(data) == zero); off += chunk {
		end := off + chunk
		if end > len(data) {
			end = len(data)
		}
		hdr := map[string]string{"Content-Type": "application/octet-stream",
			"Content-Range": "bytes " + strconv.Itoa(off) + "-" + strconv.Itoa(end-one) + "/" + strconv.Itoa(len(data))}
		resp, err := s.request(ctx, http.MethodPut, "/api/v1/file-uploads/"+url.PathEscape(up.ID), tok, hdr, bytes.NewReader(data[off:end]))
		if err != nil {
			return "", err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if len(data) == zero {
			break
		}
	}
	if err := s.call(ctx, http.MethodPost, "/api/v1/file-uploads/"+url.PathEscape(up.ID)+"/complete", tok, nil, nil); err != nil {
		return "", err
	}
	return up.ID, nil
}

func (s *Server) publishFile(ctx context.Context, tok, uploadID, name, matterID string, shared bool) (string, error) {
	var f struct {
		ID string `json:"id"`
	}
	err := s.call(ctx, http.MethodPost, "/api/v1/files", tok, map[string]any{
		"upload_id": uploadID, "name": name, "matter_id": matterID, "shared_with_client": shared, "origin": "received",
	}, &f)
	return f.ID, err
}

// Secret store for masked fields (forms.SecretStore / CreateIfAbsentStore).
// Secrets are module-owned server data, outside the public-operation allowlist.
// Drop the public step only for these secret calls, not answer-related events.

func (s *Server) PutSecret(ctx context.Context, name, value string) error {
	return s.call(withoutPublicStep(ctx), http.MethodPut, secretPath(name), "", map[string]string{"value": value}, nil)
}

func (s *Server) CreateSecretIfAbsent(ctx context.Context, name, value string) (bool, error) {
	err := s.callHdr(withoutPublicStep(ctx), http.MethodPut, secretPath(name), "", map[string]string{"If-None-Match": "*"}, map[string]string{"value": value}, nil)
	if isStatus(err, http.StatusConflict) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Server) GetSecret(ctx context.Context, name string) (string, error) {
	var out struct {
		Value string `json:"value"`
	}
	err := s.call(withoutPublicStep(ctx), http.MethodGet, secretPath(name), "", nil, &out)
	if isStatus(err, http.StatusNotFound) {
		return "", forms.ErrSecretNotFound
	}
	if err != nil {
		return "", err
	}
	return out.Value, nil
}

func secretPath(name string) string {
	return "/api/v1/modules/" + ID + "/secrets/" + url.PathEscape(name)
}

// Ensure the store satisfies the forms interfaces.
var _ forms.SecretStore = (*Server)(nil)
var _ forms.CreateIfAbsentStore = (*Server)(nil)

// Public flow signing material is independent of event delivery credentials and
// created once in the core secret store, including across concurrent starts.
func (s *Server) stepKey(ctx context.Context) ([]byte, error) {
	kept, _ := ctx.Value(pollSettingsKey{}).(*pollSettings)
	if kept != nil {
		kept.keyMu.Lock()
		defer kept.keyMu.Unlock()
		if kept.stepKey != nil && s.now().Sub(kept.keyAt) < durationMinutes(one) {
			return kept.stepKey, nil
		}
	}
	ctx = withoutPublicStep(ctx)
	const name = "public-step-signing"
	key, err := s.GetSecret(ctx, name)
	if errors.Is(err, forms.ErrSecretNotFound) {
		fresh := make([]byte, sha256.Size)
		if _, err := rand.Read(fresh); err != nil {
			return nil, err
		}
		if _, err := s.CreateSecretIfAbsent(ctx, name, hex.EncodeToString(fresh)); err != nil {
			return nil, err
		}
		key, err = s.GetSecret(ctx, name)
	}
	if err != nil {
		return nil, err
	}
	decoded, err := hex.DecodeString(key)
	if err != nil || len(decoded) != sha256.Size {
		return nil, errors.New("intake: public signing key unavailable")
	}
	if kept != nil {
		kept.stepKey, kept.keyAt = decoded, s.now()
	}
	return decoded, nil
}

func (s *Server) issueStep(nowLabel string) (string, error) {
	ctx := context.Background()
	key, err := s.stepKey(ctx)
	if err != nil {
		return "", err
	}
	ttl, err := s.intSetting(ctx, "step_token_lifetime_minutes")
	if err != nil || ttl < one {
		return "", errors.New("intake: public token lifetime unavailable")
	}
	return modulekit.IssueStepToken(key, ID, durationMinutes(ttl), s.now())
}
