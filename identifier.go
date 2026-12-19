package intake

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// maskedSSN shows a number with all but its last four digits hidden, the way the
// core shows a contact's SSN or EIN.
func maskedSSN(plain string) string {
	digits := make([]rune, 0, len(plain))
	for _, r := range plain {
		if r >= '0' && r <= '9' {
			digits = append(digits, r)
		}
	}
	if len(digits) < four {
		return "***-**-****"
	}
	return "***-**-" + string(digits[len(digits)-four:])
}

// openMasked returns the plain value of every answered top-level masked field. Only
// firm callers (attorney, staff or admin) use it; clients keep the sealed view.
func (s *Server) openMasked(ctx context.Context, def forms.Form, ans forms.Answers) map[string]string {
	out := map[string]string{}
	for id, a := range ans {
		field, ok := def.FieldByID(id)
		if !ok || field.Type != forms.TypeMasked || a.Empty() || a.Unknown {
			continue
		}
		plain, err := forms.DecryptMasked(ctx, s, field.SecretKey, a.StringValue())
		if err != nil {
			s.c.Log.Print("intake: a sealed answer could not be opened")
			continue
		}
		out[id] = plain
	}
	return out
}

// copyIdentifier writes the questionnaire's SSN answer to the client contact's core
// identifier field, so the firm reads it from the contact like any other SSN. It runs
// with a firm person's token, because the core takes an identifier only from an
// attorney, staff member or admin. A client's save waits here until the next time a
// firm person saves or opens the answers. It never fails the caller's request.
func (s *Server) copyIdentifier(ctx context.Context, v viewer, sendID string) {
	if !v.firm() || v.UserID == "" {
		return
	}
	def, _, err := s.sendForm(ctx, sendID)
	if err != nil {
		return
	}
	field, ok := def.FieldByID("ssn")
	if !ok || field.Type != forms.TypeMasked {
		return
	}
	var contact, copied string
	var sealed sql.NullString
	err = s.c.DB.QueryRowContext(ctx, `SELECT s.contact_id, coalesce(c.sealed_answer, ''), a.value_json FROM form_sends s
		LEFT JOIN answers a ON a.send_id = s.id AND a.question_id = 'ssn' AND a.state = 'answered'
		LEFT JOIN identifier_copies c ON c.send_id = s.id
		WHERE s.id = $1`, sendID).Scan(&contact, &copied, &sealed)
	if err != nil || contact == "" || !sealed.Valid || sealed.String == copied {
		return
	}
	ans, err := s.loadAnswers(ctx, sendID)
	if err != nil {
		return
	}
	a := ans.Get("ssn")
	if a.Empty() || a.Unknown {
		return
	}
	plain, err := forms.DecryptMasked(ctx, s, field.SecretKey, a.StringValue())
	if err != nil || strings.TrimSpace(plain) == "" {
		return
	}
	if err := s.call(ctx, http.MethodPatch, "/api/v1/contacts/"+url.PathEscape(contact), v.Token, map[string]any{"identifier": plain}, nil); err != nil {
		s.c.Log.Print("intake: the SSN answer could not be copied to the contact yet; it will copy on the next firm save or view")
		return
	}
	if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO identifier_copies (send_id, sealed_answer, copied_at) VALUES ($1, $2, $3)
		ON CONFLICT (send_id) DO UPDATE SET sealed_answer = EXCLUDED.sealed_answer, copied_at = EXCLUDED.copied_at`, sendID, sealed.String, s.now()); err != nil {
		s.c.Log.Print("intake: the SSN copy mark could not be saved")
	}
}
