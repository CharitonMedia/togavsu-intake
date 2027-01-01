package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Resolve omitted formats from the offered slot, including video-only days.
// The selected core attorney is also the host the phone module will use.
func (s *Server) bookingChoice(ctx context.Context, tok, date, format, attorney string) (string, string, error) {
	if format == "" {
		// Format depends on the visible all-day marker, independently of timed
		// occupancy. A continuation's own event/hold may hide its slot until the
		// reservation recheck excludes it; that must not erase a video day.
		rules, err := s.rules(ctx)
		if err != nil {
			return "", "", err
		}
		loc := s.location(ctx, tok)
		day, err := time.ParseInLocation("2006-01-02", date, loc)
		if err != nil {
			return "", "", unprocessable("Choose a valid appointment date.", nil)
		}
		events, err := s.listCalendarEvents(withoutPublicStep(ctx), "", day.UTC().Format(time.RFC3339), day.AddDate(zero, zero, one).UTC().Format(time.RFC3339))
		if err != nil {
			return "", "", err
		}
		format = "in_person"
		if videoDay(events, date, rules.VideoTitle, loc) {
			format = "video"
		}
	}

	if format != "video" {
		return format, "", nil
	}
	if attorney == "" {
		st, err := s.settings(ctx)
		if err != nil {
			return "", "", err
		}
		attorney = st["booking_attorney_user_id"]
	}
	if format == "video" {
		if attorney == "" {
			return "", "", unprocessable("Choose the booked attorney for a video consult, or set the default booking attorney in Intake settings.", nil)
		}
		users, err := listAll[struct {
			ID string `json:"id"`
		}](withoutPublicStep(ctx), s, "/api/v1/user-directory", url.Values{"ids": {attorney}, "role": {"attorney"}, "active": {"true"}}, "")
		if err != nil {
			return "", "", err
		}
		if len(users) != one || users[zero].ID != attorney {
			return "", "", unprocessable("Choose an active attorney for the video appointment.", nil)
		}
	}
	return format, attorney, nil
}

func bookingVideo(format, attorney string) *modulekit.CalendarVideo {
	if format != "video" {
		return nil
	}
	host := modulekit.ID(attorney)
	return &modulekit.CalendarVideo{Requested: true, HostUserID: &host}
}

func consultEventBody(matter string, start, end time.Time, format, attorney string) map[string]any {
	body := map[string]any{"title": consultTitle, "kind": "client_meeting", "starts_at": start.Format(time.RFC3339), "ends_at": end.Format(time.RFC3339), "matter_id": matter}
	if video := bookingVideo(format, attorney); video != nil {
		body["video"] = video
	}
	return body
}

func (s *Server) staffBookingChoice(ctx context.Context, tok, key, date, format, attorney string) (string, string, error) {
	var storedFormat string
	var storedAttorney sql.NullString
	err := s.c.DB.QueryRowContext(ctx, `SELECT format,attorney_user_id FROM call_booking_choices WHERE workflow_key=$1`, key).Scan(&storedFormat, &storedAttorney)
	if err == nil {
		saved, err := s.staffCalendarSnapshot(ctx, tok, key)
		if err != nil {
			return "", "", err
		}
		if saved != nil {
			if storedFormat != "video" {
				return storedFormat, "", nil
			}
			return storedFormat, storedAttorney.String, nil
		}
		// Omitted choices retain their original defaults. Explicit new booking
		// choices may replace them until the calendar request is saved.
		if format == "" {
			format = storedFormat
		}
		if format == storedFormat && attorney == "" {
			attorney = storedAttorney.String
		}
	}
	if err != nil && err != sql.ErrNoRows {
		return "", "", err
	}
	format, attorney, err = s.bookingChoice(ctx, tok, date, format, attorney)
	if err != nil {
		return "", "", err
	}
	if _, err = s.c.DB.ExecContext(ctx, `INSERT INTO call_booking_choices(workflow_key,format,attorney_user_id) VALUES ($1,$2,NULLIF($3,'')) ON CONFLICT (workflow_key) DO UPDATE SET format=EXCLUDED.format,attorney_user_id=EXCLUDED.attorney_user_id`, key, format, attorney); err != nil {
		return "", "", err
	}
	return format, attorney, nil
}

// A saved calendar create still runs when a later request omits or changes its
// appointment fields. Until this boundary a released/failed hold may be changed.
func (s *Server) staffCalendarSnapshot(ctx context.Context, tok, key string) (map[string]json.RawMessage, error) {
	principal, err := s.retryPrincipal(ctx, tok)
	if err != nil {
		return nil, err
	}
	var raw string
	err = s.c.DB.QueryRowContext(ctx, `SELECT derived_json FROM retry_requests WHERE principal=$1 AND method='POST' AND path='/api/v1/calendar-events' AND idempotency_key=$2`, principal, key+":event").Scan(&raw)
	if err == sql.ErrNoRows {
		err = s.c.DB.QueryRowContext(ctx, `SELECT body_json FROM fixed_requests WHERE method='POST' AND path='/api/v1/calendar-events' AND idempotency_key=$1`, key+":event").Scan(&raw)
	}
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_, derived, err := splitRequest("/api/v1/calendar-events", json.RawMessage(raw))
	return derived, err
}

// Core's installed-module reads are admin-only and reject module principals.
// Use the existing direct provider path when intake has a broker-approved link;
// otherwise leave the video request for phone. Persist the owner before create.
func (s *Server) consultEventRequest(ctx context.Context, key, matter string, start, end time.Time, format, attorney string) (map[string]any, error) {
	body := consultEventBody(matter, start, end, format, attorney)
	if format != "video" {
		return body, nil
	}
	var direct bool
	err := s.c.DB.QueryRowContext(ctx, `SELECT direct FROM calendar_link_choices WHERE workflow_key=$1`, key).Scan(&direct)
	if err == sql.ErrNoRows {
		direct, err = s.meetingsLinked(ctx)
		if err != nil {
			return nil, err
		}
		if _, err = s.c.DB.ExecContext(ctx, `INSERT INTO calendar_link_choices(workflow_key,direct) VALUES ($1,$2) ON CONFLICT DO NOTHING`, key, direct); err != nil {
			return nil, err
		}
		err = s.c.DB.QueryRowContext(ctx, `SELECT direct FROM calendar_link_choices WHERE workflow_key=$1`, key).Scan(&direct)
	}
	if err != nil {
		return nil, err
	}
	if direct {
		delete(body, "video")
	}
	return body, nil
}

const videoLinkMissing = "The video meeting link is not available. Check the calendar event and Intake's meetings provider before the consult."

func (s *Server) calendarVideoLink(ctx context.Context, tok, event string) (string, *modulekit.CalendarVideo, error) {
	var current struct {
		Location string                   `json:"location"`
		Video    *modulekit.CalendarVideo `json:"video"`
	}
	err := s.call(ctx, http.MethodGet, "/api/v1/calendar-events/"+url.PathEscape(event), tok, nil, &current)
	return current.Location, current.Video, err
}

func (s *Server) directVideoLink(ctx context.Context, key, tok, event string, start time.Time, dur int) (string, string, error) {
	var direct bool
	err := s.c.DB.QueryRowContext(ctx, `SELECT direct FROM calendar_link_choices WHERE workflow_key=$1`, key).Scan(&direct)
	if err != nil && err != sql.ErrNoRows {
		return "", "", err
	}
	location, video, err := s.calendarVideoLink(ctx, tok, event)
	if err != nil {
		return "", "", err
	}
	if !direct {
		return location, "", nil
	}
	var sent bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM calendar_direct_links WHERE calendar_event_id=$1)`, event).Scan(&sent); err != nil {
		return "", "", err
	}
	// Staff may have supplied video or a join link before a continuation
	// resumes. Do not start another meeting or overwrite their location.
	if !sent && (video != nil || location != "") {
		if location == "" {
			return "", videoLinkMissing, nil
		}
		return location, "", nil
	}
	join, message := s.videoLink(ctx, tok, event, start, dur)
	if location != "" && location != join {
		return location, message, nil
	}
	if join != "" {
		path := "/api/v1/calendar-events/" + url.PathEscape(event)
		// A coworker who started this intake may have sent this update already.
		if err := s.adoptSavedRequest(ctx, tok, savedRequest{Method: http.MethodPatch, Path: path, Key: event + ":video-link"}); err != nil {
			return "", "", err
		}
		err = s.callIdem(ctx, http.MethodPatch, path, tok, event+":video-link", map[string]any{"location": join}, nil)
	}
	return join, message, err
}

// Distinguish calendar transport failures from local storage errors.
type calendarReadError struct{ error }

func (e *calendarReadError) Unwrap() error { return e.error }

// Link status is live display data, never part of an idempotent timeline body.
func (s *Server) bookingVideoStatus(ctx context.Context, tok, key, event string) (string, string, error) {
	location, _, err := s.calendarVideoLink(ctx, tok, event)
	if err != nil {
		return "", "", &calendarReadError{err}
	}
	if location != "" {
		return location, "", nil
	}
	var direct bool
	err = s.c.DB.QueryRowContext(ctx, `SELECT direct FROM calendar_link_choices WHERE workflow_key=$1`, key).Scan(&direct)
	if err != nil && err != sql.ErrNoRows {
		return "", "", err
	}
	if direct {
		return "", videoLinkMissing, nil
	}
	return "", "", nil
}
