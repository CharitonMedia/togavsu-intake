package intake

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Agent endpoints for screen layouts. Each setup bar and Customize button on an Intake
// screen has a JSON twin under /api/layouts/{page}, so an agent can read and change a
// person's arrangement the same way the person does. The calls go to the core as the
// viewer the context token names; the core keeps the layouts and decides who may set a
// role's starting layout. The answer is the core's JSON as it came back.

// layoutPanelOps are the panel changes the Customize buttons make.
var layoutPanelOps = map[string]bool{modulekit.PanelHide: true, modulekit.PanelShow: true, modulekit.PanelUp: true,
	modulekit.PanelDown: true, modulekit.PanelSide: true, modulekit.PanelMain: true}

// layoutBody is every field a layout call may carry; each call reads the ones it needs.
type layoutBody struct {
	Past    string `json:"past"`
	Name    string `json:"name"`
	Default bool   `json:"default"`
	SetupID string `json:"setup_id"`
	Role    string `json:"role"`
}

// layoutCoreCall is one layout endpoint's call to the core.
type layoutCoreCall func(lc modulekit.LayoutClient, r *http.Request, tok, page string, b layoutBody) error

func (s *Server) layoutRoutes() []route {
	setup := func(r *http.Request) modulekit.ID { return modulekit.ID(r.PathValue("setup_id")) }
	return []route{
		{Method: "GET", Path: "/api/layouts/{page}", Op: "getLayout", Summary: "Read your arrangement of an Intake screen: panels in order, saved setups and Reset choices",
			h: s.layoutAPI(false, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, _ layoutBody) error {
				_, err := lc.Arrangement(r.Context(), tok, page)
				return err
			})},
		{Method: "POST", Path: "/api/layouts/{page}/panels/{panel}/{op}", Op: "changeLayoutPanel", Summary: "Move, hide or show one panel of an Intake screen (op is hide, show, up, down, side or main)",
			h: s.layoutAPI(true, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, b layoutBody) error {
				if !layoutPanelOps[r.PathValue("op")] {
					return notFound()
				}
				_, err := lc.PanelOp(r.Context(), tok, page, r.PathValue("panel"), r.PathValue("op"), b.Past)
				return err
			})},
		{Method: "POST", Path: "/api/layouts/{page}/setups", Op: "saveLayoutSetup", Summary: "Save your arrangement of an Intake screen as a named setup",
			h: s.layoutAPI(true, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, b layoutBody) error {
				_, err := lc.SaveSetup(r.Context(), tok, page, strings.TrimSpace(b.Name), b.Default)
				return err
			})},
		{Method: "POST", Path: "/api/layouts/{page}/setups/{setup_id}/apply", Op: "applyLayoutSetup", Summary: "Open one of your saved setups of an Intake screen",
			h: s.layoutAPI(true, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, _ layoutBody) error {
				_, err := lc.ApplySetup(r.Context(), tok, page, setup(r))
				return err
			})},
		{Method: "POST", Path: "/api/layouts/{page}/setups/{setup_id}/default", Op: "defaultLayoutSetup", Summary: "Make a saved setup your default for an Intake screen and open it",
			h: s.layoutAPI(true, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, _ layoutBody) error {
				_, err := lc.DefaultSetup(r.Context(), tok, page, setup(r))
				return err
			})},
		{Method: "POST", Path: "/api/layouts/{page}/setups/{setup_id}/rename", Op: "renameLayoutSetup", Summary: "Rename one of your saved setups of an Intake screen",
			h: s.layoutAPI(true, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, b layoutBody) error {
				_, err := lc.RenameSetup(r.Context(), tok, page, strings.TrimSpace(b.Name), setup(r))
				return err
			})},
		{Method: "POST", Path: "/api/layouts/{page}/setups/{setup_id}/overwrite", Op: "overwriteLayoutSetup", Summary: "Replace a saved setup with your current arrangement of an Intake screen",
			h: s.layoutAPI(true, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, _ layoutBody) error {
				_, err := lc.OverwriteSetup(r.Context(), tok, page, setup(r))
				return err
			})},
		{Method: "DELETE", Path: "/api/layouts/{page}/setups/{setup_id}", Op: "deleteLayoutSetup", Summary: "Delete one of your saved setups of an Intake screen",
			h: s.layoutAPI(false, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, _ layoutBody) error {
				_, err := lc.DeleteSetup(r.Context(), tok, page, setup(r))
				return err
			})},
		{Method: "POST", Path: "/api/layouts/{page}/reset", Op: "resetLayout", Summary: "Reset an Intake screen to a saved setup, your default setup, or the standard layout",
			h: s.layoutAPI(true, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, b layoutBody) error {
				_, err := lc.Reset(r.Context(), tok, page, modulekit.ID(b.SetupID))
				return err
			})},
		{Method: "POST", Path: "/api/layouts/{page}/role-layout", Op: "setRoleLayout", Summary: "Save your arrangement as the starting layout of a role (the core allows admins only)",
			h: s.layoutAPI(true, func(lc modulekit.LayoutClient, r *http.Request, tok, page string, b layoutBody) error {
				_, err := lc.SetRoleLayout(r.Context(), tok, page, b.Role)
				return err
			})},
	}
}

// layoutAPI checks the page, reads the body when the call has one, makes the call
// through the core as the viewer, and answers the core's JSON as is.
func (s *Server) layoutAPI(hasBody bool, call layoutCoreCall) func(http.ResponseWriter, *http.Request, viewer) {
	return func(w http.ResponseWriter, r *http.Request, v viewer) {
		page := r.PathValue("page")
		pages, err := declaredLayouts()
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if _, ok := pages[page]; !ok {
			s.fail(w, r, notFound())
			return
		}
		var b layoutBody
		if hasBody {
			if b, err = readLayoutBody(r); err != nil {
				s.fail(w, r, err)
				return
			}
		}
		if s.c.Core == "" || s.c.Token == "" {
			s.fail(w, r, errLayoutCore)
			return
		}
		capture := &layoutCapture{idem: strings.TrimSpace(r.Header.Get("Idempotency-Key"))}
		lc := s.layoutClient()
		lc.HTTP = capture.client(s.c.HTTP)
		if err := call(lc, r, v.Token, page, b); err != nil {
			s.fail(w, r, layoutProblem(err, capture))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(capture.body)
	}
}

var errLayoutCore = errors.New("intake: layout: no core address or module token")

// readLayoutBody reads an optional JSON body (or form fields). An empty body is fine.
func readLayoutBody(r *http.Request) (layoutBody, error) {
	var b layoutBody
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") || strings.HasPrefix(ct, "multipart/form-data") {
		_ = r.ParseForm()
		b = layoutBody{Past: r.FormValue("past"), Name: r.FormValue("name"), SetupID: r.FormValue("setup_id"), Role: r.FormValue("role"),
			Default: r.FormValue("default") == "true" || r.FormValue("default") == "on"}
		return b, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, int64(mbBytes)))
	if err != nil {
		return b, unprocessable("Send the layout change as a JSON object.", nil)
	}
	if len(bytes.TrimSpace(raw)) == zero {
		return b, nil
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return b, unprocessable("Send the layout change as a JSON object.", nil)
	}
	return b, nil
}

// layoutCapture keeps the core's answer as it came back, so the endpoint can answer it
// unchanged (a token with only layouts:write gets {"acknowledged": true}) and show the
// core's message when it refuses. It also passes the caller's Idempotency-Key on to the
// core, which replays a repeated layout write instead of making it twice.
type layoutCapture struct {
	base   http.RoundTripper
	idem   string
	status int
	body   []byte
}

func (c *layoutCapture) client(hc *http.Client) *http.Client {
	out := &http.Client{}
	if hc != nil {
		*out = *hc
	}
	c.base = out.Transport
	if c.base == nil {
		c.base = http.DefaultTransport
	}
	out.Transport = c
	return out
}

func (c *layoutCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	if c.idem != "" && req.Method != http.MethodGet && req.Method != http.MethodHead {
		req = req.Clone(req.Context())
		req.Header.Set("Idempotency-Key", c.idem)
	}
	res, err := c.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		return nil, err
	}
	c.status, c.body = res.StatusCode, raw
	res.Body = io.NopCloser(bytes.NewReader(raw))
	return res, nil
}

// layoutProblem turns a refused layout call into Intake's error shape, keeping the
// core's message, which is written for the person.
func layoutProblem(err error, c *layoutCapture) error {
	var ie *inputError
	if errors.As(err, &ie) {
		return ie
	}
	if c.status == zero {
		return err
	}
	var problem struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(c.body, &problem)
	msg := strings.TrimSpace(problem.Message)
	pick := func(fallback string) string {
		if msg != "" {
			return msg
		}
		return fallback
	}
	switch code := modulekit.Code(err); code {
	case "validation", "validation_failed":
		return unprocessable(pick("Check the layout change and try again."), nil)
	case "forbidden", "scope_denied":
		return &inputError{Status: http.StatusForbidden, Code: code, Msg: pick("You do not have permission for this action. Ask an admin for access.")}
	case "not_found":
		return &inputError{Status: http.StatusNotFound, Code: "not_found", Msg: pick("That screen, panel or setup is not there. Reload the screen and try again.")}
	case "layout_limit":
		return conflictErr("layout_limit", pick("You have saved as many setups of this screen as you can. Delete one first."), nil)
	case "conflict":
		return conflictErr("conflict", pick("You already have a saved setup with that name. Pick another name."), nil)
	case "idempotency_conflict":
		return conflictErr("idempotency_conflict", pick("That Idempotency-Key was used for a different change. Send a new key."), nil)
	case "unauthenticated":
		return errNoViewer
	default:
		if c.status >= http.StatusBadRequest && c.status < http.StatusInternalServerError && code != "" {
			return &inputError{Status: c.status, Code: code, Msg: pick("Togavsu refused the layout change.")}
		}
		return err
	}
}

// layoutOperation adds request and answer schemas to the layout endpoints in
// openapi.json.
func layoutOperation(rt route, op map[string]any) {
	if !strings.HasPrefix(rt.Path, "/api/layouts/") {
		return
	}
	text, boolean, integer := staffString(), staffBool(), staffInt()
	panel := staffObject(staffSchema{"id": text, "title": text, "tab": text, "column": staffSchema{"type": "string", "enum": []string{"main", "side"}}, "side": boolean, "hidden": boolean, "order": integer}, "id", "title", "column", "hidden")
	setup := staffObject(staffSchema{"id": text, "name": text, "default": boolean, "current": boolean}, "id", "name")
	arrangement := staffObject(staffSchema{"page": text, "panels": staffArray(panel), "setups": staffArray(setup), "reset_options": staffArray(setup),
		"current": text, "setup_limit": integer, "can_save": boolean, "acknowledged": boolean})
	arrangement["description"] = "The arrangement after the call, as the core answers it. A module token without layouts:read gets only {\"acknowledged\": true}."
	errorSchema := staffObject(staffSchema{"code": text, "message": text}, "code", "message")
	var request staffSchema
	switch {
	case strings.Contains(rt.Path, "/panels/"):
		request = staffObject(staffSchema{"past": staffSchema{"type": "string", "description": "The shown panel this one moves past. Empty moves past the next shown panel."}})
	case strings.HasSuffix(rt.Path, "/setups"):
		request = staffObject(staffSchema{"name": text, "default": boolean}, "name")
	case strings.HasSuffix(rt.Path, "/rename"):
		request = staffObject(staffSchema{"name": text}, "name")
	case strings.HasSuffix(rt.Path, "/reset"):
		request = staffObject(staffSchema{"setup_id": staffSchema{"type": "string", "description": "A Reset choice. Empty opens your default setup, else the standard layout."}})
	case strings.HasSuffix(rt.Path, "/role-layout"):
		request = staffObject(staffSchema{"role": staffSchema{"type": "string", "enum": []string{"admin", "attorney", "staff"}}}, "role")
	}
	if rt.Method != http.MethodGet {
		params, _ := op["parameters"].([]map[string]any)
		op["parameters"] = append(params, map[string]any{"name": "Idempotency-Key", "in": "header", "required": false, "schema": text,
			"description": "Optional. Send the same key to retry a change after a lost answer; the core replays the first answer instead of making the change twice."})
	}
	if request != nil {
		op["requestBody"] = staffSchema{"required": false, "content": staffSchema{"application/json": staffSchema{"schema": request}}}
	}
	op["responses"] = map[string]any{"200": staffResponse("Arrangement", arrangement), "401": staffResponse("Sign in through Togavsu", errorSchema),
		"403": staffResponse("Permission refused", errorSchema), "404": staffResponse("Screen, panel or setup not found", errorSchema),
		"409": staffResponse("Saved setups are full (layout_limit), the setup name is taken (conflict), or the Idempotency-Key was used for another change (idempotency_conflict)", errorSchema), "422": staffResponse("Correct the request", errorSchema),
		"502": staffResponse("Core unavailable; retry the same call", errorSchema)}
}
