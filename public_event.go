package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"
)

// Version the saved move key before sending its PATCH. Legacy keys have no marker.
const calendarMoveVersion = ":move:v1:"

// Keep the original create request stable even if its response is lost and the
// client chooses another slot. Persist the returned id before inserting bookings,
// then move that same event with a slot-specific update key.
func (s *Server) publicCalendarEvent(ctx context.Context, lead string, start, end time.Time, format, attorney string) (string, error) {
	var matter, snapshot, previousUpdate string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT l.matter_id,COALESCE(r.create_json,''),COALESCE(r.update_json,'') FROM leads l LEFT JOIN lead_calendar_requests r ON r.lead_id=l.id WHERE l.id=$1`, lead).Scan(&matter, &snapshot, &previousUpdate); err != nil {
		return "", err
	}
	// A pre-upgrade video create already delegated to phone. Do not switch
	// its owner if intake acquired a direct provider link since that request.
	for _, raw := range []string{snapshot, previousUpdate} {
		if raw == "" {
			continue
		}
		var original struct {
			Video map[string]any `json:"video"`
		}
		if err := json.Unmarshal([]byte(raw), &original); err != nil {
			return "", err
		}
		if original.Video != nil {
			if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO calendar_link_choices(workflow_key,direct) VALUES ($1,false) ON CONFLICT DO NOTHING`, lead); err != nil {
				return "", err
			}
		}
	}
	request, err := s.consultEventRequest(ctx, lead, matter, start.UTC(), end.UTC(), format, attorney)
	if err != nil {
		return "", err
	}
	details, err := s.leadConsult(ctx, lead)
	if err != nil {
		return "", err
	}
	if err := s.describeConsult(ctx, "", request, details, format); err != nil {
		return "", err
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO lead_calendar_events(lead_id,starts_at,ends_at) VALUES ($1,$2,$3) ON CONFLICT (lead_id) DO NOTHING`, lead, start, end)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n != int64(zero) {
		body, _ := json.Marshal(request)
		if _, err = tx.ExecContext(ctx, `INSERT INTO lead_calendar_requests(lead_id,create_json) VALUES ($1,$2)`, lead, string(body)); err != nil {
			return "", err
		}
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}

	var id sql.NullString
	if err := s.c.DB.QueryRowContext(ctx, `SELECT calendar_event_id FROM lead_calendar_events WHERE lead_id=$1`, lead).Scan(&id); err != nil {
		return "", err
	}
	if !id.Valid {
		eventID, err := s.recoverPublicCalendarEvent(ctx, lead)
		if err != nil {
			return "", err
		}
		id = sql.NullString{String: eventID, Valid: true}
	}

	// The wording Intake last gave the entry, when it was made or moved.
	var made, moved string
	sent, again := map[string]any{}, map[string]any{}
	if err := s.c.DB.QueryRowContext(ctx, `SELECT create_json,update_json FROM lead_calendar_requests WHERE lead_id=$1`, lead).Scan(&made, &moved); err != nil && err != sql.ErrNoRows {
		return "", err
	}
	for _, raw := range []string{made, moved} {
		if raw == "" {
			continue
		}
		if err := json.Unmarshal([]byte(raw), &sent); err != nil {
			return "", err
		}
	}
	if moved != "" {
		if err := json.Unmarshal([]byte(moved), &again); err != nil {
			return "", err
		}
	}

	last, err := s.recoverCalendarMove(ctx, lead, id.String)
	if err != nil {
		return "", err
	}
	body := map[string]any{"starts_at": start.UTC().Format(time.RFC3339), "ends_at": end.UTC().Format(time.RFC3339)}
	var current struct {
		Title    string         `json:"title"`
		Location string         `json:"location"`
		Notes    string         `json:"notes"`
		Video    map[string]any `json:"video"`
	}
	if err = s.call(ctx, http.MethodGet, "/api/v1/calendar-events/"+url.PathEscape(id.String), "", nil, &current); err != nil {
		return "", err
	}
	var desired map[string]any
	if video, present := request["video"]; present {
		raw, _ := json.Marshal(video)
		if err := json.Unmarshal(raw, &desired); err != nil {
			return "", err
		}
	}
	if patch, change := ownedVideoPatch(last, current.Video, desired); change {
		body["video"] = patch
	}

	// A new time can come with a new way to meet, so the wording follows it, unless
	// someone at the firm has reworded the entry since.
	for field, now := range map[string]string{"title": current.Title, "location": current.Location, "notes": current.Notes} {
		was, _ := sent[field].(string)
		want, _ := request[field].(string)
		// Wording sent with an earlier move goes with each later one, so it stays on record.
		if _, kept := again[field]; now == was && (want != was || kept) {
			body[field] = want
		}
	}

	raw, _ := json.Marshal(body)
	if _, err = s.c.DB.ExecContext(ctx, `UPDATE lead_calendar_requests SET update_json=$2,update_key=$3 WHERE lead_id=$1 AND update_json IS DISTINCT FROM $2`, lead, string(raw), lead+calendarMoveVersion+newID()); err != nil {
		return "", err
	}
	var key string
	if err = s.c.DB.QueryRowContext(ctx, `SELECT update_key FROM lead_calendar_requests WHERE lead_id=$1`, lead).Scan(&key); err != nil {
		return "", err
	}

	if err := s.callIdem(ctx, http.MethodPatch, "/api/v1/calendar-events/"+url.PathEscape(id.String), "", key, body, nil); err != nil {
		return "", err
	}
	if err := s.saveCalendarVideoState(ctx, lead, key, last, body); err != nil {
		return "", err
	}
	return id.String, nil
}

// A committed create whose response was lost still owns a calendar interval.
// Recover its original request before checking availability, so it can be
// excluded by id and later moved without creating a second event.
func (s *Server) recoverPublicCalendarEvent(ctx context.Context, lead string) (string, error) {
	var id sql.NullString
	var matter string
	var start, end time.Time
	err := s.c.DB.QueryRowContext(ctx, `SELECT e.calendar_event_id,e.starts_at,e.ends_at,l.matter_id FROM lead_calendar_events e JOIN leads l ON l.id=e.lead_id WHERE e.lead_id=$1`, lead).Scan(&id, &start, &end, &matter)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if id.Valid {
		return id.String, nil
	}
	event, err := s.replayCalendarCreate(ctx, lead, matter, start, end)
	if err != nil {
		return "", err
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE lead_calendar_events SET calendar_event_id=$2 WHERE lead_id=$1`, lead, event); err != nil {
		return "", err
	}
	return event, nil
}

// replayCalendarCreate sends the lead's saved create request again under its key and
// answers the event's id. Core answers a request it already committed with the event
// it made then; it makes the event only when the request never arrived.
func (s *Server) replayCalendarCreate(ctx context.Context, lead, matter string, start, end time.Time) (string, error) {
	if err := s.matterVisible(ctx, "", matter); err != nil {
		return "", err
	}
	body := consultEventBody(matter, start.UTC(), end.UTC(), "", "")
	var snapshot string
	err := s.c.DB.QueryRowContext(ctx, `SELECT create_json FROM lead_calendar_requests WHERE lead_id=$1`, lead).Scan(&snapshot)
	if err != nil && err != sql.ErrNoRows {
		return "", err
	}
	if snapshot != "" {
		if err = json.Unmarshal([]byte(snapshot), &body); err != nil {
			return "", err
		}
	}
	// A lead whose abandoned booking was removed from the calendar has a new key, so
	// this makes a new event instead of answering with the deleted one.
	key, err := s.calendarEventKey(ctx, lead)
	if err != nil {
		return "", err
	}
	event, err := s.createCalendarEvent(ctx, "", key, body)
	return event.ID, err
}

// Compare each field with intake's last request, never with the new intent alone.
// Provider writes and staff overrides no longer belong to intake. Whole-object
// clearing is safe only while every field still equals what intake sent.
func ownedVideoPatch(last, current, desired map[string]any) (any, bool) {
	if reflect.DeepEqual(current, last) && desired == nil && last != nil {
		return nil, true
	}
	if current == nil && last == nil && desired != nil {
		return desired, true
	}
	patch := map[string]any{}
	if current != nil && last != nil {
		for field, previous := range last {
			if reflect.DeepEqual(current[field], previous) && !reflect.DeepEqual(desired[field], previous) {
				patch[field] = desired[field]
			}
		}
	}
	return patch, len(patch) > zero
}

func (s *Server) saveCalendarVideoState(ctx context.Context, lead, key string, last map[string]any, body map[string]any) error {
	if video, present := body["video"]; present {
		if video == nil {
			last = nil
		} else {
			if last == nil {
				last = map[string]any{}
			}
			for field, value := range video.(map[string]any) {
				// Core canonicalizes a null requested field to false.
				if field == "requested" && value == nil {
					value = false
				}
				last[field] = value
			}
		}
	}
	raw, _ := json.Marshal(last)
	_, err := s.c.DB.ExecContext(ctx, `UPDATE lead_calendar_video_state SET last_json=$2,applied_update_key=$3 WHERE lead_id=$1`, lead, string(raw), key)
	return err
}

// Recover a move before reading the live event. Replaying a committed request
// returns its receipt without reapplying it over subsequent staff changes.
func (s *Server) recoverCalendarMove(ctx context.Context, lead, event string) (map[string]any, error) {
	var create, update, key string
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO lead_calendar_requests(lead_id,create_json) VALUES ($1,'') ON CONFLICT DO NOTHING`, lead); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT create_json,update_json,update_key FROM lead_calendar_requests WHERE lead_id=$1 FOR UPDATE`, lead).Scan(&create, &update, &key); err != nil {
		return nil, err
	}
	var original struct {
		Video map[string]any `json:"video"`
	}
	if create != "" {
		if err := json.Unmarshal([]byte(create), &original); err != nil {
			return nil, err
		}
	}
	raw, _ := json.Marshal(original.Video)
	if _, err := tx.ExecContext(ctx, `INSERT INTO lead_calendar_video_state(lead_id,last_json) VALUES ($1,$2) ON CONFLICT DO NOTHING`, lead, string(raw)); err != nil {
		return nil, err
	}
	var saved, applied string
	if err := tx.QueryRowContext(ctx, `SELECT last_json,applied_update_key FROM lead_calendar_video_state WHERE lead_id=$1`, lead).Scan(&saved, &applied); err != nil {
		return nil, err
	}
	// A move predating ownership tracking may reset fields now owned by staff
	// or phone. Keep its times, but let publicCalendarEvent recompute video
	// from the create snapshot and live fields. Persist the sanitized request
	// atomically with the initial state, so even a lost response is safe to replay.
	// An initialized row without an applied key may also be an interrupted
	// legacy recovery. New moves are marked when saved, before their first PATCH.
	if applied == "" && key != "" && !strings.HasPrefix(key, lead+calendarMoveVersion) {
		var body map[string]any
		if err := json.Unmarshal([]byte(update), &body); err != nil {
			return nil, err
		}
		if _, present := body["video"]; present {
			delete(body, "video")
			raw, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			update, key = string(raw), lead+calendarMoveVersion+newID()
			if _, err := tx.ExecContext(ctx, `UPDATE lead_calendar_requests SET update_json=$2,update_key=$3 WHERE lead_id=$1`, lead, update, key); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	var last map[string]any
	if err := json.Unmarshal([]byte(saved), &last); err != nil {
		return nil, err
	}
	if key != "" && key != applied {
		var body map[string]any
		if err := json.Unmarshal([]byte(update), &body); err != nil {
			return nil, err
		}
		if err := s.callIdem(ctx, http.MethodPatch, "/api/v1/calendar-events/"+url.PathEscape(event), "", key, body, nil); err != nil {
			return nil, err
		}
		if err := s.saveCalendarVideoState(ctx, lead, key, last, body); err != nil {
			return nil, err
		}
		// Reload after a whole-object clear as well as a partial update.
		return s.recoverCalendarMove(ctx, lead, event)
	}
	return last, nil
}
