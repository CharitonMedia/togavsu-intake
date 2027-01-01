package intake

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// What the firm says to someone whose case it can't take: an email staff send as they
// decline, and a page with other places to turn that the email can point to.

const (
	declineSubject = "About your case"
	helpTitle      = "Other places to turn"
	// helpMark is where the firm's words for declining name the page.
	helpMark = "{help}"
)

// declineText is the email for someone whose case the firm declines. A paragraph that names
// the help page is left out while the firm hasn't written one.
func (s *Server) declineText(ctx context.Context, host string, area *reviewArea, p leadPayload) string {
	words := firstNonEmpty(area.Decline, reviewDecline)
	if area.HelpBody == "" || host == "" {
		kept := []string{}
		for _, part := range paragraphs(words) {
			if !strings.Contains(part, helpMark) {
				kept = append(kept, part)
			}
		}
		words = strings.Join(kept, "\n\n")
	} else {
		words = strings.ReplaceAll(words, helpMark, "https://"+host+"/p/intake/help?"+url.Values{"pa": {area.AreaID}}.Encode())
	}
	firm := s.publicFirmDetails(ctx)
	text := p.First + ",\n\n" + words + "\n\n" + firm.Name
	if firm.Phone != "" {
		text += "\n" + showPhone(firm.Phone)
	}
	return text
}

// mailDecline reports whether the email went. Someone who is a contact already is written to
// on their matter; anyone else at the address they typed, which the core allows because the
// email that their case arrived went there.
func (s *Server) mailDecline(ctx context.Context, v viewer, host string, lead leadRow, p leadPayload) bool {
	area, err := s.reviewAreaFor(ctx, areaOf(lead))
	if err != nil {
		s.c.Log.Print("intake: the words for declining a case were not read")
		return false
	}
	if area == nil {
		area = &reviewArea{}
	}
	body := map[string]any{"subject": firstNonEmpty(area.DeclineSubject, declineSubject), "text": s.declineText(ctx, host, area, p)}
	if p.MatterID != "" && lead.ContactID.String != "" {
		body["matter_id"], body["to_contact_ids"] = p.MatterID, []string{lead.ContactID.String}
	} else {
		body["to_visitor"] = p.Email
	}
	if !s.mailWent(ctx, v, "intake-decline:"+lead.ID, body) {
		return false
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE case_reviews SET mail_status='sent' WHERE lead_id=$1`, lead.ID); err != nil {
		s.c.Log.Print("intake: the email's outcome was not saved")
	}
	return true
}

// mailWent sends one email as the staff member and reports whether the core says it went.
func (s *Server) mailWent(ctx context.Context, v viewer, key string, body map[string]any) bool {
	var out struct {
		Results []struct {
			Status string `json:"status"`
		} `json:"results"`
	}
	if err := s.callIdem(ctx, http.MethodPost, "/api/v1/mail/messages", v.Token, key, body, &out); err != nil {
		s.c.Log.Printf("intake: an email about a case did not go: %v", err)
		return false
	}
	for _, res := range out.Results {
		if res.Status == "sent" {
			return true
		}
	}
	return false
}

// publicHelp is the page a firm wrote for people whose cases it can't take.
func (s *Server) publicHelp(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withPublicStep(r.Context(), r.Header.Get(modulekit.PublicStepHeader)))
	if s.c.DB == nil {
		s.publicClosed(w, r, http.StatusOK)
		return
	}
	if on, err := s.publicOn(r.Context()); err != nil || !on {
		s.publicClosed(w, r, http.StatusOK)
		return
	}
	if s.limited(w, r) {
		return
	}
	var title, body string
	err := s.c.DB.QueryRowContext(r.Context(), `SELECT title,body FROM review_area_help WHERE practice_area_id=$1`, r.URL.Query().Get("pa")).Scan(&title, &body)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.fail(w, r, err)
		return
	}
	if body == "" {
		s.publicClosed(w, r, http.StatusNotFound)
		return
	}
	s.render(w, http.StatusOK, "public_help", map[string]any{"Public": true, "Title": firstNonEmpty(title, helpTitle), "Firm": s.publicFirmDetails(r.Context()), "Body": paragraphs(body)})
}
