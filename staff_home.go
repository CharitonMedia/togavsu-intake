package intake

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"time"
)

type intakeCursor struct {
	At       time.Time
	Kind, ID string
}

func staffHomeURL(token, cursor string) string {
	if cursor == "" {
		return ""
	}
	return Prefix + "/home?" + url.Values{"context": {token}, "cursor": {cursor}}.Encode()
}

// Only records on the local page are read from core. The pinned API has no
// id filter, so cache detail reads within this response and honor core access.
type staffLabels struct {
	s        *Server
	v        viewer
	matters  map[string]coreMatter
	contacts map[string]coreContact
}

func (s *Server) staffLabels(v viewer) *staffLabels {
	return &staffLabels{s: s, v: v, matters: map[string]coreMatter{}, contacts: map[string]coreContact{}}
}

func (l *staffLabels) matter(ctx context.Context, id string) (coreMatter, bool, error) {
	if id == "" {
		return coreMatter{}, true, nil
	}
	if m, ok := l.matters[id]; ok {
		return m, m.ID != "", nil
	}
	var m coreMatter
	err := l.s.call(ctx, http.MethodGet, "/api/v1/matters/"+url.PathEscape(id), l.v.Token, nil, &m)
	if isStatus(err, http.StatusNotFound) || isStatus(err, http.StatusForbidden) {
		l.matters[id] = coreMatter{}
		return coreMatter{}, false, nil
	}
	if err != nil {
		return coreMatter{}, false, err
	}
	l.matters[id] = m
	return m, true, nil
}

func (l *staffLabels) contact(ctx context.Context, id string) (coreContact, bool, error) {
	if id == "" {
		return coreContact{}, true, nil
	}
	if c, ok := l.contacts[id]; ok {
		return c, c.ID != "", nil
	}
	var c coreContact
	err := l.s.call(ctx, http.MethodGet, "/api/v1/contacts/"+url.PathEscape(id), l.v.Token, nil, &c)
	if isStatus(err, http.StatusNotFound) || isStatus(err, http.StatusForbidden) {
		l.contacts[id] = coreContact{}
		return coreContact{}, false, nil
	}
	if err != nil {
		return coreContact{}, false, err
	}
	l.contacts[id] = c
	return c, true, nil
}

func (s *Server) recentLeads(ctx context.Context, v viewer) ([]map[string]any, error) {
	rows, _, err := s.intakeList(ctx, v, "")
	return rows, err
}

func (s *Server) intakeList(ctx context.Context, v viewer, cursor string) ([]map[string]any, string, error) {
	size, err := s.intSetting(ctx, "intake_list_page_size")
	if err != nil {
		return nil, "", err
	}
	if size < one {
		return nil, "", unprocessable("Set a positive calls and leads page size in Intake settings.", nil)
	}
	var after intakeCursor
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			return nil, "", unprocessable("Open Intake again to start a new list.", nil)
		}
		if err = json.Unmarshal(b, &after); err != nil || after.At.IsZero() {
			return nil, "", unprocessable("Open Intake again to start a new list.", nil)
		}
	}
	labels := s.staffLabels(v)
	areaRows, err := s.practiceAreas(ctx, v.Token)
	if err != nil {
		return nil, "", err
	}
	areas := map[string]string{}
	for _, a := range areaRows {
		areas[a.ID] = a.Name
	}
	// Bound local candidates before core reads. Hidden rows are omitted; the
	// cursor still advances so a page of hidden rows cannot trap the list.
	rows, err := s.c.DB.QueryContext(ctx, `SELECT kind,id,contact_id,matter_id,practice_area_id,source,status,fee_status,payload,at,hits,
 (SELECT count(*) FROM card_declines d WHERE kind='lead' AND d.workflow_key='public:'||items.id),
 (SELECT count(*) FROM card_rejections r WHERE kind='lead' AND r.workflow_key='public:'||items.id),
 EXISTS(SELECT 1 FROM card_intents i JOIN card_rejections r USING(intent_id) WHERE kind='lead' AND i.workflow_key='public:'||items.id)
 AND NOT paid AND status NOT IN ('paid','booked') AND NOT EXISTS(SELECT 1 FROM approval_resolutions r WHERE r.lead_id=items.id),
 EXISTS(SELECT 1 FROM card_intents i WHERE kind='lead' AND i.workflow_key='public:'||items.id AND NULLIF(i.result_json,'')::jsonb->>'status'='approved')
 AND NOT paid AND status NOT IN ('paid','booked') AND NOT EXISTS(SELECT 1 FROM bookings b WHERE b.lead_id=items.id)
 AND NOT EXISTS(SELECT 1 FROM approval_resolutions r WHERE r.lead_id=items.id)
 FROM (
 SELECT 'lead' AS kind,id,contact_id,matter_id,practice_area_id,source,step_reached AS status,fee_status,payload_json AS payload,created_at AS at,conflict_hits_json AS hits,paid FROM leads
 UNION ALL
 SELECT 'call',id,contact_id,matter_id,practice_area_id,'Phone call' || CASE WHEN referral_source<>'' THEN ': '||referral_source ELSE '' END,CASE WHEN payment_decline_json<>'' THEN 'Card declined' WHEN calendar_event_id IS NOT NULL THEN 'Appointment booked' ELSE 'Call saved' END,payment_method,'{}',created_at,conflict_hits_json,false FROM intake_calls
 ) items WHERE ($1::timestamptz IS NULL OR (at,kind,id)<($1,$2,$3)) ORDER BY at DESC,kind DESC,id DESC LIMIT $4`, nullableTime(after.At), after.Kind, after.ID, size+one)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []map[string]any{}
	next := ""
	var last intakeCursor
	count := zero
	loc := s.location(ctx, v.Token)
	for rows.Next() {
		var kind, id, source, status, feeStatus, payload, hits string
		var contact, matter, area sql.NullString
		var at time.Time
		var declines, rejections int
		var rejected, pending bool
		if err := rows.Scan(&kind, &id, &contact, &matter, &area, &source, &status, &feeStatus, &payload, &at, &hits, &declines, &rejections, &rejected, &pending); err != nil {
			return nil, "", err
		}
		if count == size {
			b, _ := json.Marshal(last)
			next = base64.RawURLEncoding.EncodeToString(b)
			break
		}
		count++
		last = intakeCursor{at, kind, id}
		_, visibleMatter, err := labels.matter(ctx, matter.String)
		if err != nil {
			return nil, "", err
		}
		if !visibleMatter {
			continue
		}
		c, visibleContact, err := labels.contact(ctx, contact.String)
		if err != nil {
			return nil, "", err
		}
		if !visibleContact {
			continue
		}
		name := c.label()
		var details map[string]any
		_ = json.Unmarshal([]byte(payload), &details)
		if name == "" {
			in := parsePhone(details)
			name = firstNonEmpty(in.First+" "+in.Last, str(details, "phone"), "Caller details not entered")
		}
		path := "/lead?" + url.Values{"context": {v.Token}, "lead": {id}}.Encode()
		if kind == "call" {
			path = "/phone-intake/" + id + "?" + url.Values{"context": {v.Token}}.Encode()
		}
		out = append(out, map[string]any{"id": id, "kind": kind, "name": name, "practice_area": areas[area.String], "source": source, "date": at.In(loc).Format("Jan 2, 2006 3:04 PM MST"), "created_at": at, "status": status, "status_label": intakeStatusLabel(status), "step": status, "fee_status": feeStatus, "conflict_hits": json.RawMessage(hits), "url": Prefix + path, "declined_attempts": declines, "rejected_attempts": rejections, "card_rejection_unresolved": rejected, "approval_pending": pending})
	}
	return out, next, rows.Err()
}
func nullableTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
}

func (s *Server) homeAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.ensureSeed(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.homeStorage(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	leads, next, err := s.intakeList(r.Context(), v, r.URL.Query().Get("cursor"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	submitted, flags, err := s.staffHomeExtras(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	unfinished, err := s.unfinishedCalls(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	abandoned, err := s.abandonedBookings(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	leadCards, err := s.leadCards(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"leads": leads, "next_cursor": next, "submitted": submitted, "flags": flags, "unfinished": unfinished, "abandoned_bookings": abandoned, "lead_cards": leadCards})
}

// Home previews read at most one page per section and cache only those records.
func (s *Server) staffHomeExtras(ctx context.Context, v viewer) ([]map[string]any, []map[string]any, error) {
	size, err := s.intSetting(ctx, "intake_list_page_size")
	if err != nil {
		return nil, nil, err
	}
	visible := s.staffLabels(v)
	submitted := []map[string]any{}
	flags := []map[string]any{}
	loc := s.location(ctx, v.Token)
	describe := func(send, matter, contact, raw string) (map[string]any, bool, error) {
		m, ok, err := visible.matter(ctx, matter)
		if err != nil || !ok {
			return nil, false, err
		}
		c, ok, err := visible.contact(ctx, contact)
		if err != nil || !ok {
			return nil, false, err
		}
		def, err := parseDefinition(raw)
		if err != nil {
			return nil, false, err
		}
		return map[string]any{"matter_id": matter, "matter_name": m.Name, "matter_number": m.Number, "client_name": c.label(), "form_name": def.Title, "form_title": def.Title, "url": Prefix + "/matter/answers/" + send + "?" + url.Values{"context": {v.Token}}.Encode()}, true, nil
	}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT s.id,s.matter_id,s.contact_id,v.definition_json,s.submitted_at FROM form_sends s JOIN form_versions v ON v.id=s.form_version_id WHERE s.state='submitted' ORDER BY s.submitted_at DESC,s.id DESC LIMIT $1`, size)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id, matter, contact, raw string
		var at sql.NullTime
		if err := rows.Scan(&id, &matter, &contact, &raw, &at); err != nil {
			rows.Close()
			return nil, nil, err
		}
		item, ok, readErr := describe(id, matter, contact, raw)
		if readErr != nil {
			rows.Close()
			return nil, nil, readErr
		}
		if !ok {
			continue
		}
		item["id"] = id
		item["submitted_at"] = at.Time
		item["date"] = at.Time.In(loc).Format("Jan 2, 2006 3:04 PM MST")
		submitted = append(submitted, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	rows, err = s.c.DB.QueryContext(ctx, `SELECT a.send_id,a.question_id,e.new_value_json,s.matter_id,s.contact_id,v.definition_json,e.created_at FROM answer_edits e JOIN answers a ON a.id=e.answer_id JOIN form_sends s ON s.id=a.send_id JOIN form_versions v ON v.id=s.form_version_id WHERE e.editor_role='flag' ORDER BY e.created_at DESC,e.id DESC LIMIT $1`, size)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var send, q, msg, matter, contact, raw string
		var at time.Time
		if err := rows.Scan(&send, &q, &msg, &matter, &contact, &raw, &at); err != nil {
			return nil, nil, err
		}
		item, ok, readErr := describe(send, matter, contact, raw)
		if readErr != nil {
			rows.Close()
			return nil, nil, readErr
		}
		if !ok {
			continue
		}
		var message string
		if json.Unmarshal([]byte(msg), &message) != nil {
			message = msg
		}
		item["send_id"] = send
		item["question_id"] = q
		item["message"] = message
		item["date"] = at.In(loc).Format("Jan 2, 2006 3:04 PM MST")
		flags = append(flags, item)
	}
	return submitted, flags, rows.Err()
}

// Report broken local home storage before core directory lookups. A core
// visibility refusal must not turn a storage failure into a missing-record page.
func (s *Server) homeStorage(ctx context.Context) error {
	var lead, send, edit sql.NullString
	return s.c.DB.QueryRowContext(ctx, `SELECT (SELECT id FROM leads LIMIT 1),(SELECT id FROM form_sends LIMIT 1),(SELECT id FROM answer_edits LIMIT 1)`).Scan(&lead, &send, &edit)
}
