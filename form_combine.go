package intake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// A client can need two kinds of help at once, such as an estate plan and a gun trust. They
// get one questionnaire with the questions of both, and anything the two share is asked
// once. It is kept as an archived form, so staff read and print it like any other.

// combinedForm finds or makes the questionnaire for these forms as they stand now.
func (s *Server) combinedForm(ctx context.Context, ids []string) (string, error) {
	if len(ids) == one {
		return ids[zero], nil
	}
	var defs []forms.Form
	var titles, versions []string
	var rules [][]disqRule
	for _, id := range ids {
		head, version, err := s.formHead(ctx, id)
		if err != nil {
			return "", err
		}
		def, err := parseDefinition(version.Definition)
		if err != nil {
			return "", err
		}
		_, more, err := s.formRules(ctx, version.ID)
		if err != nil {
			return "", err
		}
		defs, titles, versions, rules = append(defs, def), append(titles, head.Title), append(versions, version.ID), append(rules, more)
	}
	sum := sha256.Sum256([]byte(strings.Join(versions, " ")))
	id := "combined-" + hex.EncodeToString(sum[:])
	var made bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM forms WHERE id=$1)`, id).Scan(&made); err != nil || made {
		return id, err
	}
	def, renamed := combineForms(defs)
	def.ID, def.Title = id, combinedTitle(titles)
	var kept []disqRule
	for n, list := range rules {
		for _, rule := range list {
			rule.FieldID = firstNonEmpty(renamed[n][rule.FieldID], rule.FieldID)
			if !slices.ContainsFunc(kept, func(had disqRule) bool { return reflect.DeepEqual(had, rule) }) {
				kept = append(kept, rule)
			}
		}
	}
	if err := validateDefinition(def); err != nil {
		return "", err
	}
	raw, err := json.Marshal(def)
	if err != nil {
		return "", err
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "intake-combined:"+id); err != nil {
		return "", err
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM forms WHERE id=$1)`, id).Scan(&made); err != nil || made {
		return id, err
	}
	if err := s.insertFormTx(ctx, tx, id, id, def.Title, def, kept, raw); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO form_archives(form_id,archived_at) VALUES($1,$2)`, id, s.now()); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

// combinedTitle joins the titles and says what they share once.
func combinedTitle(titles []string) string {
	const ending = " questionnaire"
	for _, title := range titles {
		if !strings.HasSuffix(title, ending) {
			return strings.Join(titles, " and ")
		}
	}
	for i := range titles {
		if i < len(titles)-one {
			titles[i] = strings.TrimSuffix(titles[i], ending)
		}
	}
	return strings.Join(titles, " and ")
}

// combineForms puts the forms one after another. It also answers, for each form, the new
// keys of the questions that had to be renamed. A question the forms share is asked once
// and is required when any of them requires it.
func combineForms(defs []forms.Form) (forms.Form, []map[string]string) {
	var out forms.Form
	var renames []map[string]string
	sections, tracks := map[string]forms.Screen{}, map[string]bool{}
	type asked struct {
		field  forms.Field
		always bool
	}
	questions := map[string]asked{}
	// required holds the shared questions that a later form requires, as that form asks them.
	required := map[string]forms.Field{}
	for n, def := range defs {
		// A question that means something else in this form keeps its own answer.
		renamed := map[string]string{}
		own := func(id string) string { return def.ID + "." + id }
		type section struct {
			track, screen int
		}
		skip := map[section]bool{}
		earlier, shown := maps.Clone(questions), maps.Clone(sections)
		for t, track := range def.Tracks {
			for i, screen := range track.Screens {
				if same, ok := shown[screen.ID]; ok && reflect.DeepEqual(same, screen) {
					skip[section{t, i}] = true
					continue
				}
				for _, field := range screen.Fields {
					had, ok := earlier[field.ID]
					if !ok {
						continue
					}
					_, demanded := required[field.ID]
					always := track.When == nil && screen.When == nil && field.When == nil
					// A question this form requires only sometimes can't be required in the
					// other form's place, so this form asks it itself.
					if !had.always || !sameQuestion(had.field, field) || field.Required && !always && !had.field.Required && !demanded {
						renamed[field.ID] = own(field.ID)
					} else if field.Required && always {
						field.AllowUnknown = field.AllowUnknown && (!demanded || required[field.ID].AllowUnknown)
						required[field.ID] = field
					}
				}
			}
		}
		for t, track := range def.Tracks {
			next := forms.Track{ID: track.ID, Title: track.Title, When: renameIn(track.When, renamed)}
			if tracks[next.ID] {
				next.ID = own(next.ID)
			}
			tracks[next.ID] = true
			for i, screen := range track.Screens {
				if skip[section{t, i}] {
					continue
				}
				kept := forms.Screen{ID: screen.ID, Title: screen.Title, When: renameIn(screen.When, renamed)}
				answerable := false
				for _, field := range screen.Fields {
					_, twice := earlier[field.ID]
					if id := renamed[field.ID]; id != "" {
						field.ID = id
					} else if twice {
						continue
					}
					questions[field.ID] = asked{field, track.When == nil && screen.When == nil && field.When == nil}
					field.When = renameIn(field.When, renamed)
					kept.Fields = append(kept.Fields, field)
					answerable = answerable || field.Type != forms.TypeReadOnly && field.Type != forms.TypeHidden
				}
				// Only the last form's closing words are the closing words.
				if !answerable && (n > zero && len(kept.Fields) < len(screen.Fields) || n < len(defs)-one && strings.Contains(strings.ToLower(screen.ID+" "+screen.Title), "review")) {
					continue
				}
				if _, ok := shown[kept.ID]; ok {
					kept.ID = own(kept.ID)
				}
				sections[kept.ID] = screen
				next.Screens = append(next.Screens, kept)
			}
			if len(next.Screens) > zero {
				out.Tracks = append(out.Tracks, next)
			}
		}
		renames = append(renames, renamed)
	}
	for _, track := range out.Tracks {
		for _, screen := range track.Screens {
			for i := range screen.Fields {
				if demand, ok := required[screen.Fields[i].ID]; ok {
					screen.Fields[i].Required = true
					screen.Fields[i].AllowUnknown = screen.Fields[i].AllowUnknown && demand.AllowUnknown
				}
			}
		}
	}
	return out, renames
}

// sameQuestion says whether one answer does for both: the same kind of answer, within the
// same limits, from the same people.
func sameQuestion(a, b forms.Field) bool {
	return a.Type == b.Type && reflect.DeepEqual(a.Options, b.Options) && reflect.DeepEqual(a.Fields, b.Fields) && a.SecretKey == b.SecretKey &&
		reflect.DeepEqual(a.Min, b.Min) && reflect.DeepEqual(a.Max, b.Max) && a.MinDate == b.MinDate && a.MaxDate == b.MaxDate && a.Pattern == b.Pattern &&
		slices.Equal(a.Audiences, b.Audiences)
}

func renameIn(c *forms.Condition, renamed map[string]string) *forms.Condition {
	if c == nil || len(renamed) == zero {
		return c
	}
	next := *c
	next.Field = firstNonEmpty(renamed[c.Field], c.Field)
	next.All, next.Any = nil, nil
	for i := range c.All {
		next.All = append(next.All, *renameIn(&c.All[i], renamed))
	}
	for i := range c.Any {
		next.Any = append(next.Any, *renameIn(&c.Any[i], renamed))
	}
	return &next
}
