package intake

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// Someone the firm said yes to gets their portal account then, and chooses a password only
// once they have picked a time, maybe days later. Until then the address where they do that
// is kept sealed, as anyone holding it could take the account.

const passwordLinkKey = "password-links"

// passwordLinkUntil leaves a day after the emailed link stops working, to finish booking in.
// The core keeps such an address at most 60 days.
func (s *Server) passwordLinkUntil(link time.Time) time.Time {
	until, last := link.AddDate(zero, zero, one), s.now().AddDate(zero, zero, sixty).Add(-durationMinutes(sixty))
	if until.After(last) {
		return last
	}
	return until
}

func (s *Server) keepPasswordLink(ctx context.Context, lead, path string, until time.Time) error {
	sealed, err := forms.EncryptMasked(ctx, s, passwordLinkKey, path)
	if err != nil {
		return err
	}
	_, err = s.c.DB.ExecContext(ctx, `INSERT INTO lead_password_links(lead_id,sealed,expires_at) VALUES($1,$2,$3) ON CONFLICT(lead_id) DO UPDATE SET sealed=EXCLUDED.sealed,expires_at=EXCLUDED.expires_at`, lead, sealed, until)
	return err
}

// passwordLink is the address kept for someone the firm approved, and whether they already
// have a password of their own.
func (s *Server) passwordLink(ctx context.Context, lead leadRow) (path string, own bool) {
	ctx = withoutPublicStep(ctx)
	var access struct {
		Active     bool `json:"active"`
		MustChange bool `json:"must_change_password"`
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/client-access?contact_id="+url.QueryEscape(lead.ContactID.String), "", nil, &access); err != nil || !access.Active {
		s.c.Log.Printf("intake: portal access could not be read for an approved client, who answers on the website: %v", err)
		return "", false
	}
	if _, err := s.c.DB.ExecContext(ctx, `DELETE FROM lead_password_links WHERE expires_at<=$1 OR lead_id=$2 AND NOT $3`, s.now(), lead.ID, access.MustChange); err != nil {
		s.c.Log.Print("intake: old addresses to choose a password were not cleared")
	}
	if !access.MustChange {
		return "", true
	}
	var sealed string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT sealed FROM lead_password_links WHERE lead_id=$1 AND expires_at>$2`, lead.ID, s.now()).Scan(&sealed); err != nil {
		return "", false
	}
	path, err := forms.DecryptMasked(ctx, s, passwordLinkKey, sealed)
	if err != nil {
		s.c.Log.Print("intake: the address to choose a password could not be opened")
		return "", false
	}
	return path, false
}
