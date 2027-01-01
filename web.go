package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// viewer is the person (or agent) the core's context token names.
type viewer struct {
	UserID   string
	Roles    []string
	MatterID string
	Token    string
}

func (v viewer) has(roles ...string) bool {
	for _, have := range v.Roles {
		for _, want := range roles {
			if have == want {
				return true
			}
		}
	}
	return false
}

func (v viewer) firm() bool   { return v.has("admin", "attorney", "staff") }
func (v viewer) admin() bool  { return v.has("admin") }
func (v viewer) client() bool { return v.has("client") }

func (v viewer) role() string {
	switch {
	case v.admin():
		return "admin"
	case v.has("attorney"):
		return "attorney"
	case v.has("staff"):
		return "staff"
	case v.client():
		return "client"
	default:
		return ""
	}
}

func contextToken(r *http.Request) string {
	if t := r.URL.Query().Get("context"); t != "" {
		return t
	}
	if t := r.Header.Get(contextHeader); t != "" {
		return t
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") || strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(int64(ten * mbBytes)); err == nil || r.ParseForm() == nil {
			return r.FormValue("context")
		}
	}
	return ""
}

var errNoViewer = errors.New("Sign in through Togavsu and open Intake again.")

func (s *Server) viewer(r *http.Request) (viewer, error) {
	return s.viewerFor(r, contextToken(r))
}

// viewerFor checks one context token with the core and answers the person it names.
func (s *Server) viewerFor(r *http.Request, tok string) (viewer, error) {
	if tok == "" {
		return viewer{}, errNoViewer
	}
	var out struct {
		UserID   string   `json:"viewer_user_id"`
		Roles    []string `json:"roles"`
		MatterID *string  `json:"matter_id"`
	}
	if err := s.call(r.Context(), http.MethodPost, "/api/v1/modules/"+ID+"/context-tokens/verify", tok, nil, &out); err != nil {
		// Only the core's refusal of the token means the person must sign in again. A
		// core that can't be reached, or fails, answers core_unavailable so the caller
		// retries instead of being told to sign in.
		var ce *coreError
		if errors.As(err, &ce) && ce.Status >= http.StatusBadRequest && ce.Status < http.StatusInternalServerError && ce.Status != http.StatusTooManyRequests {
			return viewer{}, errNoViewer
		}
		return viewer{}, fmt.Errorf("intake: check the context token: %w", err)
	}
	v := viewer{UserID: out.UserID, Roles: out.Roles, Token: tok}
	if out.MatterID != nil {
		v.MatterID = *out.MatterID
	}
	return v, nil
}

type inputError struct {
	Status int
	Code   string
	Msg    string
	Extra  map[string]any
}

func (e *inputError) Error() string { return e.Msg }

func notFound() error {
	return &inputError{Status: http.StatusNotFound, Code: "not_found", Msg: "This record is unavailable. Open Intake and choose another record."}
}

func forbidden() error {
	return &inputError{Status: http.StatusForbidden, Code: "forbidden", Msg: "You do not have permission for this action. Ask an admin for access."}
}

func unprocessable(msg string, extra map[string]any) error {
	return &inputError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Msg: msg, Extra: extra}
}

func conflictErr(code, msg string, extra map[string]any) error {
	if extra == nil {
		extra = map[string]any{}
	}
	return &inputError{Status: http.StatusConflict, Code: code, Msg: msg, Extra: extra}
}

func statusOf(err error) (int, map[string]any) {
	var ie *inputError
	if errors.As(err, &ie) {
		body := map[string]any{"code": ie.Code, "message": ie.Msg}
		for k, v := range ie.Extra {
			body[k] = v
		}
		return ie.Status, body
	}
	var ce *coreError
	if errors.As(err, &ce) {
		if ce.Code == "consult_fee_off" {
			return ce.Status, map[string]any{"code": ce.Code, "message": feeOffMessage}
		}
		if ce.Code == "consult_fee_changed" {
			body := map[string]any{"code": ce.Code, "message": "The consultation fee has changed. Review the current fee, then try again."}
			for k, v := range ce.Details {
				body[k] = v
			}
			return http.StatusConflict, body
		}
		if ce.Code == "consult_fee_unset" {
			return ce.Status, map[string]any{"code": ce.Code, "message": feeUnsetMessage}
		}
		if ce.Code == "calendar_unavailable" {
			return http.StatusServiceUnavailable, map[string]any{"code": ce.Code, "message": "A connected calendar can't be read right now, so no times are shown. Try again in a minute, or ask an admin to check Connected calendars."}
		}
		switch ce.Status {
		case http.StatusNotFound, http.StatusForbidden:
			return http.StatusNotFound, map[string]any{"code": "not_found", "message": "This record is unavailable. Open Intake and choose another record."}
		case http.StatusUnprocessableEntity, http.StatusConflict:
			return ce.Status, map[string]any{"code": ce.Code, "message": ce.Detail}
		case http.StatusTooManyRequests:
			return ce.Status, map[string]any{"code": "rate_limited", "message": ce.Detail}
		}
	}
	if errors.Is(err, errNoViewer) {
		return http.StatusUnauthorized, map[string]any{"code": "unauthenticated", "message": errNoViewer.Error()}
	}
	return http.StatusBadGateway, map[string]any{"code": "core_unavailable", "message": "Intake cannot reach the core. Retry this call with the same details."}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func wantsPage(r *http.Request) string {
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "application/x-www-form-urlencoded") && !strings.HasPrefix(ct, "multipart/form-data") {
		return ""
	}
	if r.Form == nil {
		_ = r.ParseForm()
	}
	ret := r.FormValue("_return")
	if !strings.HasPrefix(ret, "/") || strings.HasPrefix(ret, "//") || strings.Contains(ret, "..") {
		return ""
	}
	return ret
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	status, body := statusOf(err)
	if status == http.StatusBadGateway {
		s.c.Log.Printf("intake: %s %s: %v", r.Method, r.URL.Path, err)
	}
	public := strings.HasPrefix(r.URL.Path, "/api/public/") || r.URL.Path == "/start" || r.URL.Path == "/triage" || r.URL.Path == "/booking" || r.URL.Path == "/payment" || r.URL.Path == "/questionnaire" || r.URL.Path == "/case" || r.URL.Path == "/schedule" || r.URL.Path == "/today"
	browserForm := strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") || strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data")
	if public && browserForm && r.Context().Value(publicProblemKey{}) == nil {
		// Reuse the page renderer with the posted controls. The context marker
		// prevents a failed page dependency from recursively rendering again.
		_ = r.ParseForm()
		pages := map[string]string{"/api/public/lead": "triage", "/api/public/book": "booking", "/api/public/pay": "payment", "/api/public/questionnaire": "questionnaire", "/api/public/questionnaire/answers": "questionnaire", "/api/public/questionnaire/choice": "questionnaire", "/api/public/case": "case", "/api/public/case/answers": "case", "/api/public/schedule": "schedule", "/api/public/today": "today", "/api/public/same-day": "booking"}
		if page := pages[r.URL.Path]; page != "" && s.tokenOK(r) {
			ctx := context.WithValue(r.Context(), publicProblemKey{}, publicFormProblem{Status: status, Message: kindProblem(str(body, "code"), fmt.Sprint(body["message"])), Code: str(body, "code"), Issues: body["issues"]})
			ctx = withPublicStep(ctx, r.Header.Get(modulekit.PublicStepHeader))
			csrf, csrfErr := s.csrfFor(ctx, stepString(r))
			if csrfErr == nil {
				s.renderPublicStep(w, r.WithContext(ctx), "public_"+page, page, stepString(r), csrf)
				return
			}
		}
	}
	if public && browserForm || wantsPage(r) != "" || (r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/api/")) {
		data := map[string]any{"Status": status, "Body": body, "Context": contextToken(r), "Public": public}
		if public {
			data["Title"], data["Firm"] = "Let's try that again", s.publicFirmDetails(r.Context())
			data["Problem"], data["Code"] = kindProblem(str(body, "code"), fmt.Sprint(body["message"])), str(body, "code")
		}
		if strings.HasPrefix(r.URL.Path, "/client/") {
			data["InPortal"] = s.publicFirmDetails(r.Context())
			data["Title"] = "That didn't work"
			if status == http.StatusNotFound {
				data["Title"], data["Message"] = "We can't find that page", "It may have been closed. Go back to your portal and try again."
			}
		}
		s.render(w, status, "error", data)
		return
	}
	writeJSON(w, status, body)
}

func (s *Server) done(w http.ResponseWriter, r *http.Request, status int, v any) {
	if ret := wantsPage(r); ret != "" {
		u, err := url.Parse(ret)
		if err == nil {
			q := u.Query()
			q.Set("context", contextToken(r))
			if msg, _ := v.(map[string]any); msg != nil {
				if text, ok := msg["message"].(string); ok && text != "" {
					q.Set("message", text)
				}
			}
			u.RawQuery = q.Encode()
			http.Redirect(w, r, Prefix+u.String(), http.StatusSeeOther)
			return
		}
	}
	writeJSON(w, status, v)
}

type audience int

const (
	audFirm audience = iota
	audAdmin
	audClient
	audEither
)

func (s *Server) guard(kind audience, h func(http.ResponseWriter, *http.Request, viewer)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.viewer(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		switch kind {
		case audAdmin:
			if !v.admin() {
				s.fail(w, r, forbidden())
				return
			}
		case audClient:
			if !v.client() && !v.firm() {
				s.fail(w, r, forbidden())
				return
			}
		case audEither:
			if !v.firm() && !v.client() {
				s.fail(w, r, forbidden())
				return
			}
		default:
			if !v.firm() {
				s.fail(w, r, forbidden())
				return
			}
		}
		if err := s.routeAccess(r, v); err != nil {
			s.fail(w, r, err)
			return
		}
		h(w, r, v)
	}
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	name := path.Base(r.PathValue("name"))
	if name == "module-card.js" {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(modulekit.CardCaptureJS))
		return
	}
	if name == "form-kit.js" {
		// The kit's scripts for Add, Remove and "I don't know".
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = io.WriteString(w, forms.RepeatingJS+"\n"+forms.UnknownToggleJS)
		return
	}
	if name != "style.css" && name != "app.js" && name != "staff.js" && name != "forms.js" && name != "public.js" && name != "steps.js" {
		http.NotFound(w, r)
		return
	}
	root, err := pagesRoot()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	b, err := fs.ReadFile(root, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(name, ".css") {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	}
	_, _ = w.Write(b)
}

func pageTemplates() (*template.Template, error) {
	root, err := pagesRoot()
	if err != nil {
		return nil, err
	}
	return template.New("pages").Funcs(template.FuncMap{
		"prefix":       func() string { return Prefix },
		"coreCSS":      func() string { return modulekit.CoreStylesheet },
		"paymentLabel": paymentLabel,
		"statusLabel":  intakeStatusLabel,
		"money":        money,
		"phone":        showPhone,
		"clientCSS":    clientCSS,
		"link": func(ctx, p string) string {
			u, _ := url.Parse(p)
			q := u.Query()
			if ctx != "" {
				q.Set("context", ctx)
			}
			if enc := q.Encode(); enc != "" {
				return Prefix + u.Path + "?" + enc
			}
			return Prefix + p
		},
	}).ParseFS(root, "*.html")
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	t, err := pageTemplates()
	if err != nil {
		http.Error(w, "page unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		s.c.Log.Printf("intake: render %s: %v", name, err)
	}
}

func readBody(r *http.Request, max int64) ([]byte, error) {
	if max < int64(one) {
		max = int64(mbBytes)
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, max+int64(one)))
	if err != nil {
		return nil, unprocessable("The request could not be read. Submit the form again.", nil)
	}
	if int64(len(b)) > max {
		return nil, &inputError{Status: http.StatusRequestEntityTooLarge, Code: "payload_too_large", Msg: "The file is too large. Choose a smaller file."}
	}
	return b, nil
}

func bindJSON(r *http.Request, out any) error {
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct == "application/json" || ct == "" {
		dec := json.NewDecoder(io.LimitReader(r.Body, int64(mbBytes)))
		dec.UseNumber()
		if err := dec.Decode(out); err != nil && !errors.Is(err, io.EOF) {
			return unprocessable("Check the request format and send valid JSON.", nil)
		}
		return nil
	}
	if err := r.ParseForm(); err != nil {
		return unprocessable("The form could not be read. Open Intake and submit the form again.", nil)
	}
	// Form posts are copied field by field by the caller via r.Form.
	return nil
}

func formOrJSON(r *http.Request) (map[string]any, error) {
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/json") || ct == "" && r.ContentLength != int64(zero) {
		raw := peekBody(r)
		var m map[string]any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil && !errors.Is(err, io.EOF) {
			return nil, unprocessable("Check the request format and send valid JSON.", nil)
		}
		if m == nil {
			m = map[string]any{}
		}
		return m, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, unprocessable("The form could not be read. Open Intake and submit the form again.", nil)
	}
	m := map[string]any{}
	for k, vs := range r.Form {
		if len(vs) == one {
			m[k] = vs[zero]
			continue
		}
		list := make([]any, zero, len(vs))
		for _, v := range vs {
			list = append(list, v)
		}
		m[k] = list
	}
	return m, nil
}

func str(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return v.String()
	default:
		return ""
	}
}

func truth(m map[string]any, key string) bool {
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "on", "yes", "1":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func num(m map[string]any, key string) (int, bool) {
	switch v := m[key].(type) {
	case json.Number:
		i, err := v.Int64()
		if err != nil {
			f, ferr := v.Float64()
			if ferr != nil {
				return zero, false
			}
			return int(f), true
		}
		return int(i), true
	case float64:
		return int(v), true
	case string:
		if v == "" {
			return zero, false
		}
		i, err := strconv.Atoi(strings.TrimSpace(v))
		return i, err == nil
	default:
		return zero, false
	}
}

func nested(m map[string]any, key string) map[string]any {
	switch v := m[key].(type) {
	case map[string]any:
		return v
	default:
		return map[string]any{}
	}
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		last := strings.TrimSpace(parts[len(parts)-one])
		if last != "" {
			return last
		}
	}
	host, _, ok := strings.Cut(r.RemoteAddr, ":")
	if ok && host != "" {
		return host
	}
	return r.RemoteAddr
}
