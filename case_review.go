package intake

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// For some kinds of help a firm reads the case first. The person tells it on a form the
// firm picked, staff accept or decline, and only someone accepted picks a time. That
// consultation is free.

// A lead's step while its case is with the firm. An accepted one goes back to "lead" and
// on through booking like any other.
const (
	stepReview    = "review"
	stepReviewing = "reviewing"
	stepDeclined  = "declined"
)

// What a case's review stands at.
const (
	reviewOpen     = "answering"
	reviewWaiting  = "waiting"
	reviewAccepted = "accepted"
	reviewDeclined = "declined"
)

func withFirm(step string) bool {
	return step == stepReview || step == stepReviewing || step == stepDeclined
}

// What Intake says where the firm wrote nothing of its own.
const (
	reviewIntro      = "We'd like to read about your situation before we set a time to talk, so we can tell you whether we can help. There is no charge for this, or for the consultation."
	reviewReceived   = "Thank you for trusting us with this. We'll read it and get back to you about whether we can help.\n\nSending it doesn't make you a client of the firm yet, and nothing has been filed for you. If you have a deadline, it's still running."
	reviewArrival    = "Thank you for trusting us with this. Your case reached us, and someone here will read it. We'll write or call you about whether we can help.\n\nSending it doesn't make you a client of the firm yet, and nothing has been filed for you. If you have a deadline, it's still running."
	reviewInvitation = "Thank you for sending us your case. We've read it, and we'd like to talk with you about it. The consultation is free. Use this link to pick a day and time:"
	reviewDecline    = "Thank you for trusting us with your case. We've read it, and we aren't able to take it on. We know that isn't what you hoped to hear.\n\nHere are some other places to turn:\n{help}\n\nAny deadline you have is still running, so please speak with another lawyer soon."
)

type reviewArea struct {
	AreaID     string `json:"practice_area_id"`
	AreaName   string `json:"practice_area"`
	FormID     string `json:"form_id"`
	FormName   string `json:"form_name"`
	Intro      string `json:"intro"`
	Received   string `json:"received"`
	Invitation string `json:"invitation"`
	Decline    string `json:"decline"`
	// Arrival is the email that says a case arrived.
	Arrival string `json:"arrival"`
	// The subject of the email that declines, and the page it can point to.
	DeclineSubject string `json:"decline_subject"`
	HelpTitle      string `json:"help_title"`
	HelpBody       string `json:"help_body"`
	// The questions that hold the date of a decision and its kind, and how long each gives.
	DeadlineDate  string `json:"deadline_date"`
	DeadlineKind  string `json:"deadline_kind"`
	DeadlineRules string `json:"deadline_rules"`
	// What the forms page offers to pick those from.
	Dates []reviewQuestion `json:"-"`
	Kinds []reviewQuestion `json:"-"`
}

// reviewAreaFor is nil for a practice area whose visitors pick a time straight away.
func (s *Server) reviewAreaFor(ctx context.Context, area string) (*reviewArea, error) {
	rows, err := s.reviewAreas(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].AreaID == area {
			return &rows[i], nil
		}
	}
	return nil, nil
}

func (s *Server) reviewAreas(ctx context.Context) ([]reviewArea, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT a.practice_area_id,f.id,f.title,a.intro,a.received,a.invitation,a.decline,COALESCE(d.arrival,''),COALESCE(d.deadline_date,''),COALESCE(d.deadline_kind,''),COALESCE(d.deadline_rules,''),COALESCE(h.decline_subject,''),COALESCE(h.title,''),COALESCE(h.body,'') FROM review_areas a JOIN forms f ON f.id=a.form_id LEFT JOIN review_area_details d USING(practice_area_id) LEFT JOIN review_area_help h USING(practice_area_id) ORDER BY f.title,a.practice_area_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []reviewArea{}
	for rows.Next() {
		var a reviewArea
		if err := rows.Scan(&a.AreaID, &a.FormID, &a.FormName, &a.Intro, &a.Received, &a.Invitation, &a.Decline, &a.Arrival, &a.DeadlineDate, &a.DeadlineKind, &a.DeadlineRules, &a.DeclineSubject, &a.HelpTitle, &a.HelpBody); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// caseOnlyArea is the help a link on the firm's website is for, when the firm reads those
// cases first and leaves that help off its booking page. The visit is then about that alone.
func (s *Server) caseOnlyArea(ctx context.Context, readFirst []reviewArea, r *http.Request) (*clientArea, error) {
	named, posted := plainName(r.URL.Query().Get("pa")), r.PostFormValue("practice_area_id")
	if len(readFirst) == zero || named == "" && posted == "" {
		return nil, nil
	}
	all, err := s.clientAreas(ctx)
	if err != nil {
		return nil, err
	}
	for i, a := range all {
		asked := a.ID == posted || named != "" && (strings.HasPrefix(plainName(a.Name), named) || strings.HasPrefix(plainName(a.Shown()), named))
		if a.Hidden && asked && slices.ContainsFunc(readFirst, func(first reviewArea) bool { return first.AreaID == a.ID }) {
			return &all[i], nil
		}
	}
	return nil, nil
}

// reviewSetup lists every active practice area, with what the firm set for it.
func (s *Server) reviewSetup(ctx context.Context) ([]reviewArea, error) {
	areas, err := s.activePracticeAreas(ctx)
	if err != nil {
		return nil, err
	}
	set, err := s.reviewAreas(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]reviewArea, zero, len(areas))
	for _, area := range areas {
		row := reviewArea{AreaID: area.ID}
		for _, a := range set {
			if a.AreaID == area.ID {
				row = a
				if _, ver, err := s.formHead(ctx, a.FormID); err != nil {
					return nil, err
				} else if def, err := parseDefinition(ver.Definition); err != nil {
					return nil, err
				} else {
					row.Dates, row.Kinds = deadlineQuestions(def)
				}
			}
		}
		row.AreaName = area.Name
		out = append(out, row)
	}
	return out, nil
}

func (s *Server) reviewAreasAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	rows, err := s.reviewSetup(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

// saveReviewAreaAPI turns reading first on for a practice area, or off when form_id is
// empty. Cases already sent in stay on the list either way.
func (s *Server) saveReviewAreaAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	area, form := str(m, "practice_area_id"), str(m, "form_id")
	if err := s.validatePublicPracticeArea(r.Context(), area); err != nil {
		s.fail(w, r, err)
		return
	}
	if form == "" {
		if _, err := s.c.DB.ExecContext(r.Context(), `DELETE FROM review_areas WHERE practice_area_id=$1`, area); err != nil {
			s.fail(w, r, err)
			return
		}
		s.done(w, r, http.StatusOK, map[string]any{"practice_area_id": area, "form_id": ""})
		return
	}
	if err := s.activeForm(r.Context(), form); err != nil {
		s.fail(w, r, err)
		return
	}
	text := func(name string) string { return strings.TrimSpace(strings.ReplaceAll(str(m, name), "\r\n", "\n")) }
	set := reviewArea{AreaID: area, FormID: form, Arrival: text("arrival"), DeadlineDate: text("deadline_date"), DeadlineKind: text("deadline_kind"), DeadlineRules: text("deadline_rules")}
	if err := s.checkDeadline(r.Context(), &set); err != nil {
		s.fail(w, r, err)
		return
	}
	tx, err := s.c.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO review_areas(practice_area_id,form_id,intro,received,invitation,decline,updated_by,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT(practice_area_id) DO UPDATE SET form_id=EXCLUDED.form_id,intro=EXCLUDED.intro,received=EXCLUDED.received,invitation=EXCLUDED.invitation,decline=EXCLUDED.decline,updated_by=EXCLUDED.updated_by,updated_at=EXCLUDED.updated_at`,
		area, form, text("intro"), text("received"), text("invitation"), text("decline"), v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO review_area_details(practice_area_id,arrival,deadline_date,deadline_kind,deadline_rules,updated_at) VALUES($1,$2,$3,$4,$5,$6)
		ON CONFLICT(practice_area_id) DO UPDATE SET arrival=EXCLUDED.arrival,deadline_date=EXCLUDED.deadline_date,deadline_kind=EXCLUDED.deadline_kind,deadline_rules=EXCLUDED.deadline_rules,updated_at=EXCLUDED.updated_at`,
		area, set.Arrival, set.DeadlineDate, set.DeadlineKind, set.DeadlineRules, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO review_area_help(practice_area_id,decline_subject,title,body,updated_at) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT(practice_area_id) DO UPDATE SET decline_subject=EXCLUDED.decline_subject,title=EXCLUDED.title,body=EXCLUDED.body,updated_at=EXCLUDED.updated_at`,
		area, text("decline_subject"), text("help_title"), text("help_body"), s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, http.StatusOK, map[string]any{"practice_area_id": area, "form_id": form})
}

func (s *Server) activeForm(ctx context.Context, id string) error {
	var active bool
	if err := s.c.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM forms f WHERE f.id=$1 AND NOT EXISTS (SELECT 1 FROM form_archives a WHERE a.form_id=f.id))`, id).Scan(&active); err != nil {
		return err
	}
	if !active {
		return unprocessable("Choose a form from the list. An archived form can't be used online.", nil)
	}
	return nil
}

// publicFees are the consult fees a visitor pays. Someone the firm accepted after reading
// their case pays nothing.
func (s *Server) publicFees(ctx context.Context, p leadPayload) (consultFees, error) {
	if p.Free {
		return consultFees{}, nil
	}
	return s.consultFees(ctx, "")
}

// caseReview is one person's case.
type caseReview struct {
	LeadID, VersionID, State, Note, Mail string
	Answers                              forms.Answers
	Conflicts                            json.RawMessage
	Submitted, LinkExpires               sql.NullTime
}

func (s *Server) loadReview(ctx context.Context, lead string) (caseReview, error) {
	c := caseReview{LeadID: lead}
	var answers, conflicts string
	err := s.c.DB.QueryRowContext(ctx, `SELECT form_version_id,answers_json,state,note,conflicts_json,mail_status,submitted_at,link_expires_at FROM case_reviews WHERE lead_id=$1`, lead).
		Scan(&c.VersionID, &answers, &c.State, &c.Note, &conflicts, &c.Mail, &c.Submitted, &c.LinkExpires)
	if errors.Is(err, sql.ErrNoRows) {
		return c, notFound()
	}
	if err != nil {
		return c, err
	}
	c.Conflicts = json.RawMessage(conflicts)
	return c, json.Unmarshal([]byte(answers), &c.Answers)
}

func (s *Server) versionForm(ctx context.Context, version string) (forms.Form, error) {
	var raw string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT definition_json FROM form_versions WHERE id=$1`, version).Scan(&raw); err != nil {
		return forms.Form{}, err
	}
	return parseDefinition(raw)
}

// startReview opens the case a new lead is about to describe.
func (s *Server) startReview(ctx context.Context, lead string, area *reviewArea) error {
	_, ver, err := s.formHead(ctx, area.FormID)
	if err != nil {
		return err
	}
	_, err = s.c.DB.ExecContext(ctx, `INSERT INTO case_reviews(lead_id,form_version_id,state,created_at,updated_at) VALUES($1,$2,$3,$4,$4)`, lead, ver.ID, reviewOpen, s.now())
	return err
}

// reviewForm is the form a visitor answers about their case, and their answers so far. An
// admin's preview keeps none.
func (s *Server) reviewForm(ctx context.Context, lead leadRow) (forms.Form, caseReview, error) {
	if previewNonce(ctx) == "" {
		c, err := s.loadReview(ctx, lead.ID)
		if err != nil {
			return forms.Form{}, c, err
		}
		def, err := s.versionForm(ctx, c.VersionID)
		return def, c, err
	}
	c := caseReview{LeadID: lead.ID, State: reviewOpen, Answers: forms.Answers{}}
	area, err := s.reviewAreaFor(ctx, areaOf(lead))
	if err != nil {
		return forms.Form{}, c, err
	}
	if area == nil {
		return forms.Form{}, c, unprocessable("This kind of help no longer has its case read first. Start the preview again.", nil)
	}
	_, ver, err := s.formHead(ctx, area.FormID)
	if err != nil {
		return forms.Form{}, c, err
	}
	def, err := parseDefinition(ver.Definition)
	return def, c, err
}

func (s *Server) publicReview(w http.ResponseWriter, r *http.Request) {
	s.publicPage(w, r, "public_case", "case")
}

func (s *Server) publicReviewSubmit(w http.ResponseWriter, r *http.Request) {
	s.publicReviewPost(w, r, true)
}

// publicReviewSave keeps the answers so far and checks one section of them.
func (s *Server) publicReviewSave(w http.ResponseWriter, r *http.Request) {
	s.publicReviewPost(w, r, false)
}

func (s *Server) publicReviewPost(w http.ResponseWriter, r *http.Request, submit bool) {
	st, ok := s.publicPostToken(w, r)
	if !ok {
		return
	}
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	preview := previewNonce(ctx) != ""
	lead, err := s.leadForStep(r, str(m, "lead_id"))
	if err == nil {
		err = s.bindToken(r, lead)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	key := "review:" + lead.ID
	if err := s.claimCall(ctx, key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer s.releaseCall(context.WithoutCancel(ctx), key)
	saved, c, err := s.reviewForm(ctx, lead)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if c.State != reviewOpen || lead.Step != stepReview {
		s.fail(w, r, conflictErr("already_submitted", "We already have your case, thank you. To change something, just call us.", nil))
		return
	}
	def, _ := publicForm(saved)
	posted, err := s.postedAnswers(r, def)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	answers := forms.MergeFormSubmit(c.Answers, posted, def)
	if !preview {
		if err := forms.SealAnswers(ctx, s, def, answers); err != nil {
			s.fail(w, r, err)
			return
		}
		raw, err := json.Marshal(answers)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if _, err := s.c.DB.ExecContext(ctx, `UPDATE case_reviews SET answers_json=$2,updated_at=$3 WHERE lead_id=$1`, lead.ID, string(raw), s.now()); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if !submit {
		s.publicSectionSaved(w, r, st, lead, saved, answers)
		return
	}
	if issues := forms.Validate(def, answers, forms.AudienceClient); len(issues) > zero {
		s.fail(w, r, unprocessable("Please answer the required questions, then send it again.", map[string]any{"issues": issues}))
		return
	}
	if preview {
		err = s.previewReviewed(ctx, lead)
	} else {
		err = s.caseSent(ctx, lead.ID)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if wantsPage(r) != "" {
		s.publicRedirect(w, r, "case", lead.ID, stepString(r))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead.ID, "state": reviewWaiting})
}

// caseSent puts a finished case on the firm's list.
func (s *Server) caseSent(ctx context.Context, lead string) error {
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE case_reviews SET state=$2,submitted_at=$3,updated_at=$3 WHERE lead_id=$1`, lead, reviewWaiting, s.now()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE leads SET step_reached=$2,updated_at=$3 WHERE id=$1`, lead, stepReviewing, s.now()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.alertIntakeFollowup(ctx, "review:"+lead, "A case is waiting for you to read it.", "/modules/intake/tabs/review?lead="+url.QueryEscape(lead))
	s.mailCaseArrived(ctx, lead)
	return nil
}

// mailCaseArrived tells someone their case reached the firm. They aren't a contact yet, so
// it goes with their own visit, to the address they just typed. It names nothing they told
// us, since a mailbox can be shared. Without mail, or on a core that can't do this, the page
// they are on already says the same.
func (s *Server) mailCaseArrived(ctx context.Context, id string) {
	lead, err := s.loadLead(ctx, id)
	var p leadPayload
	if err == nil {
		err = json.Unmarshal([]byte(lead.Payload), &p)
	}
	var area *reviewArea
	if err == nil {
		area, err = s.reviewAreaFor(ctx, areaOf(lead))
	}
	if err == nil {
		if area == nil {
			area = &reviewArea{}
		}
		firm := s.publicFirmDetails(ctx)
		text := p.First + ",\n\n" + firstNonEmpty(area.Arrival, reviewArrival) + "\n\n" + firm.Name
		if firm.Phone != "" {
			text += "\n" + showPhone(firm.Phone)
		}
		err = s.callIdem(ctx, http.MethodPost, "/api/v1/mail/messages", "", id+":arrived", map[string]any{"subject": firm.Name + ": we have your case", "text": text, "to_visitor": p.Email}, nil)
	}
	if err != nil {
		s.c.Log.Printf("intake: the email that a case arrived was not sent: %v", err)
	}
}

// previewReviewed moves an admin's preview to where the firm has said yes.
func (s *Server) previewReviewed(ctx context.Context, lead leadRow) error {
	_, p, err := s.previewState(ctx)
	if err != nil {
		return err
	}
	p.Free = true
	return s.savePreview(ctx, lead.ID, "lead", areaOf(lead), p)
}

// reviewPageData fills the page a visitor describes their case on, or the one that says
// the firm has it.
func (s *Server) reviewPageData(r *http.Request, data map[string]any, lead leadRow, p leadPayload, status int, missed map[string]string) error {
	ctx := r.Context()
	area, err := s.reviewAreaFor(ctx, areaOf(lead))
	if err != nil {
		return err
	}
	if area == nil {
		area = &reviewArea{}
	}
	if lead.Step != stepReview {
		data["Received"], data["Intro"] = true, paragraphs(firstNonEmpty(area.Received, reviewReceived))
		if data["Preview"] != nil {
			data["NextURL"] = "/p/intake/booking?" + url.Values{"lead": {lead.ID}, "step_token": {stepString(r)}}.Encode()
		}
		return nil
	}
	saved, c, err := s.reviewForm(ctx, lead)
	if err != nil {
		return err
	}
	def, left := publicForm(saved)
	if left {
		data["DocumentsNote"] = reviewDocumentsNote
	}
	fillKnownAnswers(def, c.Answers, p)
	if status != http.StatusOK || data["Preview"] != nil {
		c.Answers = forms.MergeFormSubmit(c.Answers, forms.ParseFormAnswers(def, r.Form), def)
	}
	data["Intro"] = paragraphs(firstNonEmpty(area.Intro, reviewIntro))
	data["Questions"], err = publicQuestions(def, c.Answers, missed)
	return err
}

const reviewDocumentsNote = "Have documents for us? Please keep them handy. We'll ask for them if we can help."

// publicSchedule is where the link in an acceptance email lands. Opening it changes
// nothing, since mail programs open links on their own.
func (s *Server) publicSchedule(w http.ResponseWriter, r *http.Request) {
	s.publicPage(w, r, "public_schedule", "schedule")
}

const linkGone = "This link has expired, or we sent you a newer one. Please use the newest email from us, or call us and we'll set a time with you."

func (s *Server) publicScheduleStart(w http.ResponseWriter, r *http.Request) {
	if !s.publicPost(w, r) {
		return
	}
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var lead, step string
	err = s.c.DB.QueryRowContext(r.Context(), `SELECT l.id,l.step_reached FROM (SELECT lead_id,link_hash,link_expires_at,state FROM case_reviews UNION ALL SELECT lead_id,link_hash,link_expires_at,state FROM same_day_requests) c JOIN leads l ON l.id=c.lead_id WHERE c.link_hash=$1 AND c.link_expires_at>$2 AND c.state=$3`, linkHash(str(m, "code")), s.now(), reviewAccepted).Scan(&lead, &step)
	if errors.Is(err, sql.ErrNoRows) {
		s.fail(w, r, &inputError{Status: http.StatusNotFound, Code: "link_expired", Msg: linkGone})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	next, err := s.rotateLead(r.Context(), lead)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page := "booking"
	if step == "booked" || step == "paid" {
		page = "questionnaire"
	}
	if wantsPage(r) != "" {
		s.publicRedirect(w, r, page, lead, next)
		return
	}
	csrf, err := s.csrfFor(r.Context(), next)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead, "step_token": next, "csrf": csrf, "next": page})
}

func linkHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// firmHost is the address the staff member is using, which is the one clients use too.
func firmHost(r *http.Request) string { return r.Header.Get("X-Forwarded-Host") }

// answersToMatter saves an accepted case on its matter, as a questionnaire the client
// submitted.
func (s *Server) answersToMatter(ctx context.Context, v viewer, c caseReview, matter, contact string) error {
	def, err := s.versionForm(ctx, c.VersionID)
	if err != nil {
		return err
	}
	send := c.LeadID + "-review"
	if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO form_sends(id,matter_id,contact_id,form_version_id,state,track_id,created_at,submitted_at,updated_at) VALUES($1,$2,$3,$4,'submitted','',$5,$5,$6) ON CONFLICT(id) DO NOTHING`, send, matter, contact, c.VersionID, c.Submitted.Time, s.now()); err != nil {
		return err
	}
	person := viewer{UserID: "public:" + c.LeadID, Roles: []string{"client"}}
	for id, answer := range c.Answers {
		if err := s.upsertAnswer(ctx, send, id, answer, person, true); err != nil {
			return err
		}
	}
	if err := s.flagDisqualifiers(ctx, v, send, c.VersionID, def, c.Answers, matter); err != nil {
		return err
	}
	s.copyIdentifier(ctx, v, send)
	return nil
}

// acceptReviewAPI says yes to a case and emails the person a link to pick a time. With a
// possible conflict it opens the matter, shows the hits and sends nothing until the call
// comes again with conflicts_checked. On an accepted case it sends a new link.
func (s *Server) acceptReviewAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	key := "review:" + id
	if err := s.claimCall(ctx, key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer s.releaseCall(context.WithoutCancel(ctx), key)
	lead, c, err := s.decidable(ctx, id, reviewWaiting, reviewAccepted)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if lead.Step == "booked" || lead.Step == "paid" {
		s.fail(w, r, conflictErr("already_booked", "This person already picked a time.", nil))
		return
	}
	var p leadPayload
	if err := json.Unmarshal([]byte(lead.Payload), &p); err != nil {
		s.fail(w, r, err)
		return
	}
	contact, hits := lead.ContactID.String, []any{}
	if c.State == reviewAccepted {
		err = json.Unmarshal(c.Conflicts, &hits)
	} else if contact, err = s.openPublicMatter(ctx, lead, &p); err == nil {
		hits, err = s.publicConflicts(ctx, lead, p)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	raw, err := json.Marshal(hits)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE case_reviews SET conflicts_json=$2,updated_at=$3 WHERE lead_id=$1`, id, string(raw), s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	out := map[string]any{"lead_id": id, "matter_id": p.MatterID, "contact_id": contact, "conflict_hits": hits}
	if len(hits) > zero && c.State == reviewWaiting && !truth(m, "conflicts_checked") {
		out["state"], out["sent"] = c.State, false
		out["message"] = "Nothing was sent. The conflict check found possible matches. Read them, then accept or decline."
		s.done(w, r, http.StatusOK, out)
		return
	}
	if c.State == reviewWaiting {
		if err := s.answersToMatter(ctx, v, c, p.MatterID, contact); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	link, until, err := s.reviewLink(ctx, r, v, lead, p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.approvedPortalAccess(ctx, v, lead.ID, contact, p.Email, until)
	sent := s.mailReviewLink(ctx, v, lead, p, contact, link)
	out["state"], out["sent"], out["link"] = reviewAccepted, sent, link
	out["message"] = "Accepted. The link to pick a time was emailed."
	if !sent {
		out["message"] = "Accepted, but the email didn't go. Send the person this link yourself: " + link
	}
	s.done(w, r, http.StatusOK, out)
}

func (s *Server) decidable(ctx context.Context, id string, states ...string) (leadRow, caseReview, error) {
	c, err := s.loadReview(ctx, id)
	if err != nil {
		return leadRow{}, c, err
	}
	for _, state := range states {
		if c.State == state {
			lead, err := s.loadLead(ctx, id)
			return lead, c, err
		}
	}
	return leadRow{}, c, conflictErr("already_decided", "This case was already decided, or the person is still writing it. Open Intake to see where it stands.", nil)
}

// linkCode is the secret in a link the firm emails.
func linkCode() (string, error) {
	random := make([]byte, idempotencyKeyBytes*two)
	_, err := rand.Read(random)
	return base64.RawURLEncoding.EncodeToString(random), err
}

// reviewLink accepts the case and makes its link, good until the time it answers. An older link stops working.
func (s *Server) reviewLink(ctx context.Context, r *http.Request, v viewer, lead leadRow, p leadPayload) (link string, until time.Time, err error) {
	days, err := s.intSetting(ctx, "review_link_days")
	if err != nil {
		return "", until, err
	}
	if days < one {
		return "", until, unprocessable("Set how many days a link to pick a time lasts in Intake settings.", nil)
	}
	code, err := linkCode()
	if err != nil {
		return "", until, err
	}
	until = s.now().Add(durationMinutes(days * hoursPerDay * sixty))
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", until, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE case_reviews SET state=$2,link_hash=$3,link_expires_at=$4,mail_status='not_sent',decided_by=$5,decided_at=$6,updated_at=$6 WHERE lead_id=$1`,
		lead.ID, reviewAccepted, linkHash(code), until, v.UserID, s.now()); err != nil {
		return "", until, err
	}
	if lead.Step == stepReviewing {
		p.Free = true
		raw, err := json.Marshal(p)
		if err != nil {
			return "", until, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE leads SET step_reached='lead',payload_json=$2,updated_at=$3 WHERE id=$1`, lead.ID, string(raw), s.now()); err != nil {
			return "", until, err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", until, err
	}
	return "https://" + firmHost(r) + "/p/intake/schedule?" + url.Values{"code": {code}}.Encode(), until, nil
}

// mailReviewLink reports whether the email went.
func (s *Server) mailReviewLink(ctx context.Context, v viewer, lead leadRow, p leadPayload, contact, link string) bool {
	area, err := s.reviewAreaFor(ctx, areaOf(lead))
	if err != nil || area == nil {
		area = &reviewArea{}
	}
	if !s.mailLink(ctx, v, p, contact, link, s.publicFirmDetails(ctx).Name+": pick a time to talk", firstNonEmpty(area.Invitation, reviewInvitation)) {
		return false
	}
	if _, err := s.c.DB.ExecContext(ctx, `UPDATE case_reviews SET mail_status='sent' WHERE lead_id=$1`, lead.ID); err != nil {
		s.c.Log.Print("intake: the email's outcome was not saved")
	}
	return true
}

// mailLink emails a person the link that lets them pick a time, and reports whether the
// core says it went.
func (s *Server) mailLink(ctx context.Context, v viewer, p leadPayload, contact, link, subject, opening string) bool {
	firm := s.publicFirmDetails(ctx)
	text := p.First + ",\n\n" + opening + "\n\n" + link + "\n\n" + firm.Name
	if firm.Phone != "" {
		text += "\n" + showPhone(firm.Phone)
	}
	return s.mailWent(ctx, v, "intake-review:"+linkHash(link), map[string]any{"subject": subject, "text": text, "matter_id": p.MatterID, "to_contact_ids": []string{contact}})
}

// declineReviewAPI says no to a case. Sealed answers, such as a Social Security number,
// are deleted with it: the firm has no reason to hold them. With email it then sends the
// person the firm's words, and on a declined case whose email didn't go it tries that again.
func (s *Server) declineReviewAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	m, err := formOrJSON(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	key := "review:" + id
	if err := s.claimCall(ctx, key); err != nil {
		s.fail(w, r, err)
		return
	}
	defer s.releaseCall(context.WithoutCancel(ctx), key)
	states, tell := []string{reviewWaiting}, truth(m, "email")
	if tell {
		states = append(states, reviewDeclined)
	}
	lead, c, err := s.decidable(ctx, id, states...)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var p leadPayload
	if err := json.Unmarshal([]byte(lead.Payload), &p); err != nil {
		s.fail(w, r, err)
		return
	}
	if c.State == reviewDeclined {
		if c.Mail == "sent" {
			s.fail(w, r, conflictErr("already_sent", "This person was already emailed.", nil))
			return
		}
		s.declined(w, r, v, lead, p, tell)
		return
	}
	kept := forms.Answers{}
	for field, answer := range c.Answers {
		if _, _, sealed, err := storedAnswer(field, answer); err == nil && !sealed {
			kept[field] = answer
		}
	}
	raw, err := json.Marshal(kept)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE case_reviews SET state=$2,answers_json=$3,note=$4,decided_by=$5,decided_at=$6,updated_at=$6 WHERE lead_id=$1`, id, reviewDeclined, string(raw), str(m, "note"), v.UserID, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `UPDATE leads SET step_reached=$2,updated_at=$3 WHERE id=$1`, id, stepDeclined, s.now()); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.declined(w, r, v, lead, p, tell)
}

// declined emails the person when staff asked for that, and says what came of it.
func (s *Server) declined(w http.ResponseWriter, r *http.Request, v viewer, lead leadRow, p leadPayload, tell bool) {
	sent, message := false, "Declined. Nothing was sent. The words to send are below."
	if tell {
		if sent = s.mailDecline(r.Context(), v, firmHost(r), lead, p); sent {
			message = "Declined. Your words were emailed to " + p.Email + "."
		} else {
			message = "Declined, but the email didn't go. The words to send are below."
		}
	}
	if p.MatterID != "" {
		message += " Close the matter that was opened for the conflict check."
	}
	s.done(w, r, http.StatusOK, map[string]any{"lead_id": lead.ID, "state": reviewDeclined, "sent": sent, "matter_id": p.MatterID, "message": message})
}

// reviewsAPI lists the cases waiting for the firm, the closest deadline first and then the
// longest wait.
func (s *Server) reviewsAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	rows, err := s.waitingReviews(r.Context(), v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}

func (s *Server) waitingReviews(ctx context.Context, v viewer) ([]map[string]any, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT c.lead_id,c.submitted_at,l.practice_area_id,l.payload_json,c.form_version_id,c.answers_json FROM case_reviews c JOIN leads l ON l.id=c.lead_id WHERE c.state=$1 ORDER BY c.submitted_at,c.lead_id`, reviewWaiting)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type found struct {
		id, area string
		at       time.Time
		p        leadPayload
		c        caseReview
	}
	var list []found
	for rows.Next() {
		var f found
		var area sql.NullString
		var raw, answers string
		if err := rows.Scan(&f.id, &f.at, &area, &raw, &f.c.VersionID, &answers); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(answers), &f.c.Answers); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &f.p); err != nil {
			return nil, err
		}
		f.area = area.String
		list = append(list, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []map[string]any{}
	if len(list) == zero {
		return out, nil
	}
	areas, err := s.practiceAreas(ctx, v.Token)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, a := range areas {
		names[a.ID] = a.Name
	}
	readFirst, err := s.reviewAreas(ctx)
	if err != nil {
		return nil, err
	}
	bands, err := s.deadlineBands(ctx)
	if err != nil {
		return nil, err
	}
	loc, today := s.location(ctx, v.Token), s.firmToday(ctx, v.Token)
	for _, f := range list {
		var set *reviewArea
		if i := slices.IndexFunc(readFirst, func(a reviewArea) bool { return a.AreaID == f.area }); i >= zero {
			set = &readFirst[i]
		}
		row, err := s.caseDeadline(ctx, set, f.c, bands, today)
		if err != nil {
			return nil, err
		}
		if row == nil {
			row = map[string]any{}
		}
		out = append(out, row)
		maps.Copy(row, map[string]any{"lead_id": f.id, "name": strings.TrimSpace(f.p.First + " " + f.p.Last), "practice_area": names[f.area],
			"submitted_at": f.at.UTC().Format(time.RFC3339), "date": f.at.In(loc).Format("Jan 2, 2006 3:04 PM MST"),
			"url": Prefix + "/review?" + url.Values{"context": {v.Token}, "lead": {f.id}}.Encode()})
	}
	place := func(row map[string]any) int {
		return slices.Index(deadlineOrder, firstNonEmpty(str(row, "deadline"), deadlineUnknown))
	}
	slices.SortStableFunc(out, func(a, b map[string]any) int {
		return cmp.Or(cmp.Compare(place(a), place(b)), cmp.Compare(str(a, "deadline_on"), str(b, "deadline_on")))
	})
	return out, nil
}

func (s *Server) reviewAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	out, _, _, err := s.reviewView(r.Context(), v, firmHost(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// reviewView is one case as staff read it. A Social Security number shows its last four
// digits here, and in full on the matter once the case is accepted.
func (s *Server) reviewView(ctx context.Context, v viewer, host, id string) (map[string]any, caseReview, leadPayload, error) {
	var p leadPayload
	c, err := s.loadReview(ctx, id)
	if err != nil {
		return nil, c, p, err
	}
	lead, err := s.loadLead(ctx, id)
	if err != nil {
		return nil, c, p, err
	}
	if err := json.Unmarshal([]byte(lead.Payload), &p); err != nil {
		return nil, c, p, err
	}
	if err := s.handoffLinks(ctx, v, lead.ContactID.String, p.MatterID); err != nil {
		return nil, c, p, err
	}
	def, err := s.versionForm(ctx, c.VersionID)
	if err != nil {
		return nil, c, p, err
	}
	shown := s.openMasked(ctx, def, c.Answers)
	sections := []map[string]any{}
	for _, track := range def.Tracks {
		for _, screen := range track.Screens {
			if !forms.Eval(track.When, c.Answers) || !forms.Eval(screen.When, c.Answers) {
				continue
			}
			fields := []map[string]any{}
			for _, f := range screen.Fields {
				if f.Type == forms.TypeHidden || f.Type == forms.TypeFile || f.Type == forms.TypeReadOnly || !forms.Eval(f.When, c.Answers) {
					continue
				}
				text := answerText(f, c.Answers.Get(f.ID))
				if plain, ok := shown[f.ID]; ok {
					text = maskedSSN(plain)
				}
				fields = append(fields, map[string]any{"question_id": f.ID, "label": f.Label, "answer": text})
			}
			sections = append(sections, map[string]any{"title": screen.Title, "answers": fields})
		}
	}
	area, err := s.reviewAreaFor(ctx, areaOf(lead))
	if err != nil {
		return nil, c, p, err
	}
	if area == nil {
		area = &reviewArea{}
	}
	out := map[string]any{"lead_id": id, "state": c.State, "name": strings.TrimSpace(p.First + " " + p.Last), "email": p.Email, "phone": p.Phone, "situation": p.Situation, "others": p.Others,
		"note": c.Note, "conflict_hits": c.Conflicts, "matter_id": p.MatterID, "mail_status": c.Mail, "sections": sections, "booked": lead.Step == "booked" || lead.Step == "paid"}
	bands, err := s.deadlineBands(ctx)
	if err != nil {
		return nil, c, p, err
	}
	deadline, err := s.caseDeadline(ctx, area, c, bands, s.firmToday(ctx, v.Token))
	if err != nil {
		return nil, c, p, err
	}
	maps.Copy(out, deadline)
	if c.Submitted.Valid {
		out["submitted_at"] = c.Submitted.Time.UTC().Format(time.RFC3339)
	}
	if c.LinkExpires.Valid {
		out["link_expires_at"] = c.LinkExpires.Time.UTC().Format(time.RFC3339)
	}
	if c.State == reviewDeclined || c.State == reviewWaiting {
		out["decline_text"], out["decline_subject"] = s.declineText(ctx, host, area, p), firstNonEmpty(area.DeclineSubject, declineSubject)
	}
	return out, c, p, nil
}

func (s *Server) reviewPage(w http.ResponseWriter, r *http.Request, v viewer) {
	out, c, _, err := s.reviewView(r.Context(), v, firmHost(r), r.URL.Query().Get("lead"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var hits []map[string]any
	if err := json.Unmarshal(c.Conflicts, &hits); err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderScreen(w, r, v, http.StatusOK, "review", layoutReview, r.URL.Path, map[string]any{"Title": "Case to review", "Case": out, "Hits": hits, "Context": contextToken(r), "CSRF": r.Header.Get(modulekit.FrameSessionCSRFHeader), "Message": r.URL.Query().Get("message")}, false)
}
