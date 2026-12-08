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

// Read directories in core pages, once per list, without retaining core records
// or making a detail call for every row. Core applies the viewer's walls.
func (s *Server) intakeDirectories(ctx context.Context, v viewer) (map[string]coreMatter, map[string]coreContact, map[string]string, error) {
	matters, err := s.listMatters(ctx, v.Token, "")
	if err != nil {
		return nil, nil, nil, err
	}
	contacts, err := listAll[coreContact](ctx, s, "/api/v1/contacts", nil, v.Token)
	if err != nil {
		return nil, nil, nil, err
	}
	areas, err := s.practiceAreas(ctx, v.Token)
	if err != nil {
		return nil, nil, nil, err
	}
	mm := map[string]coreMatter{}
	cc := map[string]coreContact{}
	aa := map[string]string{}
	for _, m := range matters {
		mm[m.ID] = m
	}
	for _, c := range contacts {
		cc[c.ID] = c
	}
	for _, a := range areas {
		aa[a.ID] = a.Name
	}
	return mm, cc, aa, nil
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
	matters, contacts, areas, err := s.intakeDirectories(ctx, v)
	if err != nil {
		return nil, "", err
	}
	// Filter by the directories before applying the page bound. Hidden records
	// cannot enter an opaque cursor or consume a visible row's place.
	matterIDs := []string{}
	contactIDs := []string{}
	for id := range matters {
		matterIDs = append(matterIDs, id)
	}
	for id := range contacts {
		contactIDs = append(contactIDs, id)
	}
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
 ) items WHERE ($1::timestamptz IS NULL OR (at,kind,id)<($1,$2,$3)) AND (matter_id IS NULL OR matter_id=ANY($5::text[])) AND (contact_id IS NULL OR contact_id=ANY($6::text[])) ORDER BY at DESC,kind DESC,id DESC LIMIT $4`, nullableTime(after.At), after.Kind, after.ID, size+one, matterIDs, contactIDs)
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
		if matter.Valid {
			if _, ok := matters[matter.String]; !ok {
				continue
			}
		}
		c, visibleContact := contacts[contact.String]
		if contact.Valid && !visibleContact {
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
		out = append(out, map[string]any{"id": id, "kind": kind, "name": name, "practice_area": areas[area.String], "source": source, "date": at.In(loc).Format("Jan 2, 2006 3:04 PM MST"), "created_at": at, "status": status, "step": status, "fee_status": feeStatus, "conflict_hits": json.RawMessage(hits), "url": Prefix + path, "declined_attempts": declines, "rejected_attempts": rejections, "card_rejection_unresolved": rejected, "approval_pending": pending})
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

	writeJSON(w, http.StatusOK, map[string]any{"leads": leads, "next_cursor": next, "submitted": submitted, "flags": flags})
}

// Home previews are bounded and use one paginated core matter list for labels
// and wall checks. The questionnaire tab provides the complete matter history.
func (s *Server) staffHomeExtras(ctx context.Context, v viewer) ([]map[string]any, []map[string]any, error) {
	size, err := s.intSetting(ctx, "intake_list_page_size")
	if err != nil {
		return nil, nil, err
	}
	matters, err := s.listMatters(ctx, v.Token, "")
	if err != nil {
		return nil, nil, err
	}
	visible := map[string]coreMatter{}
	for _, m := range matters {
		visible[m.ID] = m
	}
	matterIDs := []string{}
	for id := range visible {
		matterIDs = append(matterIDs, id)
	}
	submitted := []map[string]any{}
	flags := []map[string]any{}
	link := func(matter string) string {
		return Prefix + "/matter/questionnaires?" + url.Values{"context": {v.Token}, "matter_id": {matter}}.Encode()
	}
	rows, err := s.c.DB.QueryContext(ctx, `SELECT s.id,s.matter_id,f.title,s.submitted_at FROM form_sends s JOIN form_versions v ON v.id=s.form_version_id JOIN forms f ON f.id=v.form_id WHERE s.state='submitted' AND s.matter_id=ANY($2::text[]) ORDER BY s.submitted_at DESC,s.id DESC LIMIT $1`, size, matterIDs)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id, matter, title string
		var at sql.NullTime
		if err := rows.Scan(&id, &matter, &title, &at); err != nil {
			rows.Close()
			return nil, nil, err
		}
		m, ok := visible[matter]
		if !ok {
			continue
		}
		submitted = append(submitted, map[string]any{"id": id, "matter_id": matter, "matter_name": m.Name, "matter_number": m.Number, "form_title": title, "submitted_at": at.Time, "url": link(matter)})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	rows, err = s.c.DB.QueryContext(ctx, `SELECT a.send_id,a.question_id,e.new_value_json,s.matter_id FROM answer_edits e JOIN answers a ON a.id=e.answer_id JOIN form_sends s ON s.id=a.send_id WHERE e.editor_role='flag' AND s.matter_id=ANY($2::text[]) ORDER BY e.created_at DESC,e.id DESC LIMIT $1`, size, matterIDs)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var send, q, msg, matter string
		if err := rows.Scan(&send, &q, &msg, &matter); err != nil {
			return nil, nil, err
		}
		m, ok := visible[matter]
		if !ok {
			continue
		}
		var message string
		if json.Unmarshal([]byte(msg), &message) != nil {
			message = msg
		}
		flags = append(flags, map[string]any{"send_id": send, "question_id": q, "message": message, "matter_name": m.Name, "matter_number": m.Number, "url": link(matter)})
	}
	return submitted, flags, rows.Err()
}

// Report broken local home storage before core directory lookups. A core
// visibility refusal must not turn a storage failure into a missing-record page.
func (s *Server) homeStorage(ctx context.Context) error {
	var lead, send, edit sql.NullString
	return s.c.DB.QueryRowContext(ctx, `SELECT (SELECT id FROM leads LIMIT 1),(SELECT id FROM form_sends LIMIT 1),(SELECT id FROM answer_edits LIMIT 1)`).Scan(&lead, &send, &edit)
}
