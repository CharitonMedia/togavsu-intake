package intake

import (
	"context"
	"database/sql"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
)

// portalExisting marks a lead whose new matter went on a contact the firm already had.
const portalExisting = "existing"

// portalOff marks a client whose portal account the firm has turned off.
const portalOff = "turned_off"

// portalEmailInUse marks a lead whose email already signs in a different contact.
const portalEmailInUse = "email_in_use"

const emailInUseReason = "Another contact's portal account uses this email, so this client can't see the new matter. If it's the same person, add that contact to the matter. If not, give this contact another email and access."

// Both reasons are also notice titles, which the core holds to 200 characters.
const returningReason = "Returning client, matched by email and name: the new matter is on their existing contact. If they have never signed in to the portal, give them access from the contact."

// checkPublicContact refuses a name, email or phone the firm could not use, before the
// visitor picks a time or pays. It stores the phone with its country code.
func (s *Server) checkPublicContact(ctx context.Context, p *leadPayload) error {
	if strings.TrimSpace(p.First) == "" || strings.TrimSpace(p.Last) == "" {
		return unprocessable("Please enter your first and last name.", nil)
	}
	if addr, err := mail.ParseAddress(p.Email); err != nil || addr.Address != p.Email {
		return unprocessable("Please enter your email address, like name@example.com.", nil)
	}
	needed, err := s.boolSetting(ctx, "public_address_required")
	if err != nil {
		return err
	}
	if needed && (strings.TrimSpace(p.StreetAddress) == "" || strings.TrimSpace(p.PostalCode) == "") {
		return unprocessable("Please add your street address and ZIP code.", nil)
	}
	phone, err := s.staffPhone(ctx, p.Phone)
	if err != nil {
		return err
	}
	p.Phone = phone
	return nil
}

func sameName(a, b string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
}

// publicContact is the contact a paid public intake goes on. A returning client keeps
// the one they have: portal sign-in belongs to one contact, so a matter on a second
// contact for the same person would be out of their sight. Only a single contact with
// this exact email and name counts, because family members share addresses. The choice
// is saved before any other write, so a retry makes the same one. The visitor is never
// told that a match was found.
func (s *Server) publicContact(ctx context.Context, lead leadRow, p leadPayload) (id string, returning bool, err error) {
	var status string
	err = s.c.DB.QueryRowContext(ctx, `SELECT portal_status FROM lead_portal_access WHERE lead_id=$1`, lead.ID).Scan(&status)
	if err != nil && err != sql.ErrNoRows {
		return "", false, err
	}
	if lead.ContactID.Valid {
		return lead.ContactID.String, status == portalExisting, nil
	}
	match, reason, err := s.sameClient(ctx, p)
	if err != nil {
		return "", false, err
	}
	returning = len(match) == one
	if returning {
		id = match[zero].ID
	} else {
		made, err := s.createContact(ctx, "", lead.ID+":contact", p.First, p.Last, p.DOB)
		if err != nil {
			return "", false, err
		}
		id = made.ID
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	if returning {
		if _, err := tx.ExecContext(ctx, `INSERT INTO lead_portal_access(lead_id,portal_status,portal_reason) VALUES($1,$2,$3) ON CONFLICT(lead_id) DO UPDATE SET portal_status=EXCLUDED.portal_status,portal_reason=EXCLUDED.portal_reason`, lead.ID, portalExisting, reason); err != nil {
			return "", false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE leads SET contact_id=$2 WHERE id=$1`, lead.ID, id); err != nil {
		return "", false, err
	}
	return id, returning, tx.Commit()
}

// sameClient is who a new visit belongs to, and how we know. A client who came from the
// portal is that contact, as long as they booked in their own name and not for someone else.
func (s *Server) sameClient(ctx context.Context, p leadPayload) ([]coreContact, string, error) {
	if p.Again != "" {
		if c, err := s.knownContact(ctx, p.Again); err == nil && (sameName(c.GivenName+" "+c.FamilyName, p.First+" "+p.Last) || sameName(c.label(), p.First+" "+p.Last)) {
			return []coreContact{c}, anotherVisitReason, nil
		}
	}
	match, err := s.returningContacts(ctx, p)
	return match, returningReason, err
}

// returningContacts lists the contacts with this name and email. The core matches an
// email letter for letter, so a contact saved with capitals is found by phone instead
// and its emails compared here.
func (s *Server) returningContacts(ctx context.Context, p leadPayload) ([]coreContact, error) {
	byEmail, err := s.listContactsByEmail(ctx, "", p.Email)
	if err != nil {
		return nil, err
	}
	all, err := s.matchContacts(ctx, "", p.Email, p.Phone)
	if err != nil {
		return nil, err
	}
	var match []coreContact
	for _, row := range all {
		if row.Archived || !(sameName(row.GivenName+" "+row.FamilyName, p.First+" "+p.Last) || sameName(row.label(), p.First+" "+p.Last)) {
			continue
		}
		same := pickListed(byEmail, row.ID)
		if !same {
			emails, err := listAll[struct {
				Email string `json:"email"`
			}](ctx, s, "/api/v1/contact-emails", url.Values{"contact_id": {row.ID}}, "")
			if err != nil {
				return nil, err
			}
			for _, e := range emails {
				same = same || strings.EqualFold(e.Email, p.Email)
			}
		}
		if same {
			match = append(match, row)
		}
	}
	return match, nil
}

// saveContactDetails puts a new client's phone, email and address on their contact. A
// returning client's contact is left as it is: anyone can type a name and email online,
// so what they entered goes in a note for staff to check.
func (s *Server) saveContactDetails(ctx context.Context, lead leadRow, p leadPayload, contact, phone string) error {
	if err := s.createPhone(ctx, "", lead.ID+":phone", contact, phone); err != nil {
		return err
	}
	if err := s.createEmail(ctx, "", lead.ID+":email", contact, p.Email); err != nil {
		return err
	}
	if p.StreetAddress == "" {
		return nil
	}
	err := s.callIdem(ctx, http.MethodPost, "/api/v1/contact-addresses", "", lead.ID+":address", map[string]any{"contact_id": contact, "label": "home", "primary": true, "line1": p.StreetAddress, "city": p.City, "region": p.Region, "postal_code": p.PostalCode}, nil)
	status, reason := "made", ""
	if err != nil {
		status, reason = "not_made", followupReason(err)+" The street address is saved on this lead. Add it from the contact."
		s.c.Log.Printf("intake: public contact address not saved: %v", err)
		s.alertIntakeFollowup(ctx, "address:"+lead.ID, "Street address saved on the intake lead. Add it from the contact.", "/modules/intake/tabs/start?lead="+lead.ID)
	}
	if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO lead_contact_details(lead_id,address_status,address_reason) VALUES($1,$2,$3) ON CONFLICT(lead_id) DO UPDATE SET address_status=EXCLUDED.address_status,address_reason=EXCLUDED.address_reason`, lead.ID, status, reason); err != nil {
		s.c.Log.Print("intake: contact address outcome could not be saved")
	}
	return nil
}

func returningNote(p leadPayload, phone string) string {
	note := "This client booked online and already had a contact here. Check that it is them, and that these details match the contact."
	if p.Again != "" {
		note = "This client came from the client portal to book another visit. Check that these details match the contact."
	}
	note += "\nPhone: " + phone + "\nEmail: " + p.Email
	if p.StreetAddress != "" {
		note += "\nAddress: " + p.StreetAddress + ", " + strings.TrimSpace(p.City+" "+p.Region+" "+p.PostalCode)
	}
	return note
}
