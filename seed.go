package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// SeedForm is the general firm intake questionnaire. It names no firm, fee, town,
// attorney, notary or practice. A firm edits or copies it.
func SeedForm() forms.Form {
	req := true
	unknown := true
	return forms.Form{
		ID:    "general-intake",
		Title: "General intake questionnaire",
		Tracks: []forms.Track{{
			ID:    "general",
			Title: "General",
			Screens: []forms.Screen{
				{ID: "about_you", Title: "About you", Fields: []forms.Field{
					{ID: "first_name", Type: forms.TypeText, Label: "First name", Required: req},
					{ID: "last_name", Type: forms.TypeText, Label: "Last name", Required: req},
					{ID: "date_of_birth", Type: forms.TypeDate, Label: "Date of birth", AllowUnknown: unknown},
					{ID: "ssn", Type: forms.TypeMasked, Label: "Social Security number", Help: "Only if you'd like to share it now. We store it locked.", SecretKey: "intake-ssn"},
					{ID: "already_represented", Type: forms.TypeBoolean, Label: "Do you already have a lawyer for this?"},
				}},
				{ID: "contact", Title: "Contact details", Fields: []forms.Field{
					{ID: "email", Type: forms.TypeEmail, Label: "Email", Required: req},
					{ID: "phone", Type: forms.TypeTel, Label: "Phone", Required: req},
					{ID: "address", Type: forms.TypeAddress, Label: "Mailing address"},
				}},
				{ID: "other_people", Title: "Other people involved", Fields: []forms.Field{
					{ID: "others", Type: forms.TypeRepeating, Label: "Anyone else involved, for a conflict check", Help: "Naming someone here doesn't contact them.", Fields: []forms.Field{
						{ID: "name", Type: forms.TypeText, Label: "Name"},
						{ID: "relationship", Type: forms.TypeText, Label: "How they are involved"},
					}},
				}},
				{ID: "what_happened", Title: "What happened", Fields: []forms.Field{
					{ID: "situation", Type: forms.TypeTextarea, Label: "What happened, in your own words", Help: "There's no wrong way to tell it. Start wherever makes sense to you.", Required: req},
					{ID: "when_happened", Type: forms.TypeDate, Label: "When did it happen?", AllowUnknown: unknown},
				}},
				{ID: "deadlines", Title: "Deadlines and court dates", Fields: []forms.Field{
					{ID: "deadline", Type: forms.TypeTextarea, Label: "Deadlines you know about", Help: "If a letter or court paper gave you a date, put it here.", AllowUnknown: unknown},
					{ID: "court_date", Type: forms.TypeDate, Label: "A court date you know about", AllowUnknown: unknown},
				}},
				{ID: "documents", Title: "Documents you have", Fields: []forms.Field{
					{ID: "papers", Type: forms.TypeFile, Label: "A document you want us to see"},
				}},
				{ID: "heard", Title: "How you heard about us", Fields: []forms.Field{
					{ID: "referral", Type: forms.TypeText, Label: "How did you hear about us?"},
				}},
				{ID: "consent", Title: "Consent", Fields: []forms.Field{
					{ID: "consent", Type: forms.TypeBoolean, Label: "I agree you may use these answers to see whether you can help me", Required: req},
				}},
			},
		}},
	}
}

// Seed inserts the general questionnaire when the firm has none. Migrations do not
// insert it: the form is data, written at runtime.
func (s *Server) Seed(ctx context.Context) error {
	if s.c.DB == nil {
		return nil
	}
	var n int
	if err := s.c.DB.QueryRowContext(ctx, `SELECT count(*) FROM forms WHERE slug = $1`, SeedForm().ID).Scan(&n); err != nil {
		return err
	}
	if n > zero {
		return nil
	}
	def, err := json.Marshal(SeedForm())
	if err != nil {
		return err
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.now()
	formID := newID()
	verID := newID()
	var inserted string
	err = tx.QueryRowContext(ctx, `INSERT INTO forms (id, slug, title, created_at, updated_at) VALUES ($1,$2,$3,$4,$4) ON CONFLICT (slug) DO NOTHING RETURNING id`, formID, SeedForm().ID, SeedForm().Title, now).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO form_versions (id, form_id, version_number, definition_json, created_at) VALUES ($1,$2,$3,$4,$5)`,
		verID, formID, one, string(def), now); err != nil {
		return err
	}
	for _, opt := range []string{"a_dispute", "a_deadline", "something_else"} {
		tracks, _ := json.Marshal([]string{"general"})
		if _, err := tx.ExecContext(ctx, `INSERT INTO triage_maps (id, form_version_id, option_value, track_ids_json) VALUES ($1,$2,$3,$4)`,
			newID(), verID, opt, string(tracks)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO disqualifier_rules (id, form_version_id, field_id, op, value_json, message) VALUES ($1,$2,$3,$4,$5,$6)`,
		newID(), verID, "already_represented", "eq", "true", "This person may already have a lawyer. Staff should review. They can still submit."); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) ensureSeed(ctx context.Context) error {
	if err := s.Seed(ctx); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}
