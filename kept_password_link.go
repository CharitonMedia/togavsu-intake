package intake

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"
)

// Someone the firm said yes to gets their portal account then, and chooses a password only
// once they have picked a time, maybe days later. Until then the address where they do that
// is sealed with the module's secrets, as anyone holding it could take the account.

// keptPasswordLink is that address and the last moment it works.
type keptPasswordLink struct {
	Path  string    `json:"path"`
	Until time.Time `json:"until"`
}

func passwordLinkSecret(lead string) string { return "choose-password:" + lead }

// passwordLinkUntil leaves a day after the emailed link stops working, to finish booking in.
// The core keeps such an address at most 60 days.
func (s *Server) passwordLinkUntil(link time.Time) time.Time {
	until, last := link.AddDate(zero, zero, one), s.now().AddDate(zero, zero, sixty).Add(-durationMinutes(sixty))
	if until.After(last) {
		return last
	}
	return until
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
		return "", false
	}
	if !access.MustChange {
		return "", true
	}
	raw, err := s.GetSecret(ctx, passwordLinkSecret(lead.ID))
	var kept keptPasswordLink
	if err != nil || json.Unmarshal([]byte(raw), &kept) != nil || !kept.Until.After(s.now()) {
		return "", false
	}
	return kept.Path, false
}
