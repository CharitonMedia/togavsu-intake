package intake

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// A client who is signed in to the portal can book another visit. They leave the portal for
// the website's booking page with a signed note of who they are, so the page starts with
// what the firm already knows and the new matter goes on the contact they have.

// anotherVisit is that note. It is signed and not kept, and lasts as long as the link is fresh.
type anotherVisit struct {
	Contact string    `json:"contact"`
	Until   time.Time `json:"until"`
}

const anotherVisitReason = "Returning client, signed in to the client portal when they booked: the new matter is on their existing contact."

func (s *Server) anotherVisitMark(ctx context.Context, body string) (string, error) {
	key, err := s.stepKey(ctx)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("another-visit:" + ID + ":" + body))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// anotherVisitURL is where a signed-in client books another visit, and empty while the firm
// takes no bookings online.
func (s *Server) anotherVisitURL(ctx context.Context, v viewer) string {
	if !v.client() || v.firm() {
		return ""
	}
	if on, err := s.publicOn(ctx); err != nil || !on {
		return ""
	}
	me, err := s.currentClient(ctx, v)
	if err != nil {
		return ""
	}
	raw, err := json.Marshal(anotherVisit{Contact: me.Contact, Until: s.now().Add(durationMinutes(sixty))})
	if err != nil {
		return ""
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	mark, err := s.anotherVisitMark(ctx, body)
	if err != nil {
		s.c.Log.Print("intake: the link to book another visit was not made")
		return ""
	}
	return "/p/intake/start?" + url.Values{"again": {body + "." + mark}}.Encode()
}

// anotherVisitContact is the contact a note names, or empty when it is old or not ours.
func (s *Server) anotherVisitContact(ctx context.Context, note string) string {
	body, mark, ok := strings.Cut(note, ".")
	if !ok {
		return ""
	}
	want, err := s.anotherVisitMark(ctx, body)
	if err != nil || !hmac.Equal([]byte(want), []byte(mark)) {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	var visit anotherVisit
	if err != nil || json.Unmarshal(raw, &visit) != nil || !visit.Until.After(s.now()) {
		return ""
	}
	return visit.Contact
}

// knownContact answers a contact that is still in use.
func (s *Server) knownContact(ctx context.Context, id string) (c coreContact, err error) {
	if err = s.call(withoutPublicStep(ctx), http.MethodGet, "/api/v1/contacts/"+url.PathEscape(id), "", nil, &c); err == nil && c.Archived {
		err = notFound()
	}
	return c, err
}

// anotherVisitValues fills the first page with what the firm has for a client who came from
// the portal. What can't be read is left for them to type, as for anyone.
func (s *Server) anotherVisitValues(ctx context.Context, note string) url.Values {
	id := s.anotherVisitContact(ctx, note)
	if id == "" {
		return nil
	}
	ctx = withoutPublicStep(ctx)
	c, err := s.knownContact(ctx, id)
	if err != nil {
		return nil
	}
	type detail struct {
		Primary  bool   `json:"primary"`
		Archived bool   `json:"archived"`
		Email    string `json:"email"`
		E164     string `json:"e164"`
		Line1    string `json:"line1"`
		City     string `json:"city"`
		Region   string `json:"region"`
		Postal   string `json:"postal_code"`
	}
	main := func(kind string) detail {
		rows, err := listAll[detail](ctx, s, "/api/v1/contact-"+kind, url.Values{"contact_id": {id}}, "")
		rows = slices.DeleteFunc(rows, func(d detail) bool { return d.Archived })
		if err != nil || len(rows) == zero {
			return detail{}
		}
		return rows[max(zero, slices.IndexFunc(rows, func(d detail) bool { return d.Primary }))]
	}
	home := main("addresses")
	return url.Values{"again": {note}, "first_name": {c.GivenName}, "last_name": {c.FamilyName}, "email": {main("emails").Email}, "phone": {showPhone(main("phones").E164)},
		"street_address": {home.Line1}, "city": {home.City}, "region": {home.Region}, "postal_code": {home.Postal}}
}

// offerAnotherVisit puts that link on a client's page in the portal.
func (s *Server) offerAnotherVisit(ctx context.Context, v viewer, d map[string]any) {
	if to := s.anotherVisitURL(ctx, v); to != "" {
		d["AnotherVisit"], d["AnotherVisitText"] = to, s.clientWords(ctx, nil)["again_link"]
	}
}
