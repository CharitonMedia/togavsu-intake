package intake

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strings"
	"time"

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
// firm person saves or opens the answers. Freshness is tracked per contact so reading
// an older send never overwrites a newer answer. It never fails the caller's request.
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
	var contact, copiedSend, copiedSealed string
	var sendCreated time.Time
	var sealed sql.NullString
	var answerUpdated, copiedUpdated, copiedSendCreated sql.NullTime
	err = s.c.DB.QueryRowContext(ctx, `SELECT s.contact_id, s.created_at, a.value_json, a.updated_at,
		coalesce(c.send_id, ''), coalesce(c.sealed_answer, ''), c.answer_updated_at, cs.created_at
		FROM form_sends s
		LEFT JOIN answers a ON a.send_id = s.id AND a.question_id = 'ssn' AND a.state = 'answered'
		LEFT JOIN identifier_copies c ON c.contact_id = s.contact_id
		LEFT JOIN form_sends cs ON cs.id = c.send_id
		WHERE s.id = $1`, sendID).Scan(&contact, &sendCreated, &sealed, &answerUpdated, &copiedSend, &copiedSealed, &copiedUpdated, &copiedSendCreated)
	if err != nil || contact == "" || !sealed.Valid || !answerUpdated.Valid {
		return
	}
	if copiedUpdated.Valid {
		if copiedSend == sendID && sealed.String == copiedSealed {
			return
		}
		if answerUpdated.Time.Before(copiedUpdated.Time) {
			return
		}
		if answerUpdated.Time.Equal(copiedUpdated.Time) && copiedSend != sendID {
			if copiedSendCreated.Valid && (sendCreated.Before(copiedSendCreated.Time) || (sendCreated.Equal(copiedSendCreated.Time) && sendID < copiedSend)) {
				return
			}
		}
	}
	var hasNewer bool
	err = s.c.DB.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM form_sends s2
		JOIN answers a2 ON a2.send_id = s2.id AND a2.question_id = 'ssn' AND a2.state = 'answered' AND a2.sealed = TRUE
		WHERE s2.contact_id = $1 AND s2.id <> $2
		  AND (a2.updated_at > $3
		    OR (a2.updated_at = $3 AND (s2.created_at > $4 OR (s2.created_at = $4 AND s2.id > $2))))
	)`, contact, sendID, answerUpdated.Time, sendCreated).Scan(&hasNewer)
	if err != nil || hasNewer {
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
	if err := markCopied(ctx, s.c.DB, contact, sendID, sealed.String, answerUpdated.Time, s.now()); err != nil {
		s.c.Log.Print("intake: the SSN copy mark could not be saved")
	}
}

// markCopied notes that the contact already reflects this SSN answer, unless it reflects
// a newer one.
func markCopied(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, contact, sendID, sealed string, answered, now time.Time) error {
	_, err := db.ExecContext(ctx, `INSERT INTO identifier_copies (contact_id, send_id, answer_updated_at, sealed_answer, copied_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (contact_id) DO UPDATE
		SET send_id = EXCLUDED.send_id,
		    answer_updated_at = EXCLUDED.answer_updated_at,
		    sealed_answer = EXCLUDED.sealed_answer,
		    copied_at = EXCLUDED.copied_at
		WHERE identifier_copies.answer_updated_at < EXCLUDED.answer_updated_at
		   OR (identifier_copies.answer_updated_at = EXCLUDED.answer_updated_at AND (
		        identifier_copies.send_id = EXCLUDED.send_id
		        OR (SELECT created_at FROM form_sends WHERE id = identifier_copies.send_id) < (SELECT created_at FROM form_sends WHERE id = EXCLUDED.send_id)
		        OR ((SELECT created_at FROM form_sends WHERE id = identifier_copies.send_id) = (SELECT created_at FROM form_sends WHERE id = EXCLUDED.send_id) AND identifier_copies.send_id < EXCLUDED.send_id)
		      ))`, contact, sendID, answered, sealed, now)
	return err
}
