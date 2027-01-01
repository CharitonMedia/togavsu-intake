package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// consultTitle is a consultation's calendar title when the firm hasn't worded its own.
const consultTitle = "Consult"

// consultDetails is who a consultation is with, for its calendar entry.
type consultDetails struct {
	Client, Phone, Email, AreaID string
	Emergency                    bool
}

// leadConsult reads the details a visitor gave for lead.
func (s *Server) leadConsult(ctx context.Context, lead string) (consultDetails, error) {
	var raw, area string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT payload_json,COALESCE(practice_area_id,'') FROM leads WHERE id=$1`, lead).Scan(&raw, &area); err != nil {
		return consultDetails{}, err
	}
	var p leadPayload
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return consultDetails{}, err
		}
	}
	return consultDetails{Client: strings.TrimSpace(p.First + " " + p.Last), Phone: p.Phone, Email: p.Email, AreaID: area, Emergency: p.Emergency}, nil
}

// describeConsult words the calendar entry in body the way the firm set: its title, and
// with consult_event_details on, the client's details in the notes and the firm's address
// on an in-person one.
func (s *Server) describeConsult(ctx context.Context, tok string, body map[string]any, d consultDetails, format string) error {
	st, err := s.settings(ctx)
	if err != nil {
		return err
	}
	said := map[string]string{"in_person": "In person", "telephone": "Telephone"}[format]
	if format == "video" {
		said = s.clientWords(ctx, map[string]string{})["video_name"]
	}
	title := strings.NewReplacer("{client}", d.Client, "{format}", said).Replace(strings.TrimSpace(st["consult_event_title"]))
	if title != "" {
		body["title"] = title
	}
	on, err := s.boolSetting(ctx, "consult_event_details")
	if err != nil || !on {
		return err
	}
	var notes []string
	line := func(label, value string) {
		if value != "" {
			notes = append(notes, label+": "+value)
		}
	}
	if d.AreaID != "" {
		areas, err := s.practiceAreas(ctx, tok)
		if err != nil {
			return err
		}
		for _, area := range areas {
			if area.ID == d.AreaID {
				line("Practice area", area.Name)
			}
		}
	}
	tier := "standard"
	if d.Emergency {
		tier = "emergency"
	}
	line("Consultation", tier)
	line("Format", said)
	line("Phone", d.Phone)
	line("Email", d.Email)
	body["notes"] = strings.Join(notes, "\n")
	if format != "in_person" {
		return nil
	}
	var firm firmProfile
	if err := s.call(ctx, http.MethodGet, "/api/v1/firm-profile", tok, nil, &firm); err != nil {
		return err
	}
	if address := strings.Join(strings.Fields(firm.Address), " "); address != "" {
		body["location"] = address
	}
	return nil
}
