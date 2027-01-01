-- What a firm says when it can't take a case it read: the subject of that email, and a page
-- with other places to turn that the email can point to.
CREATE TABLE review_area_help (
  practice_area_id TEXT PRIMARY KEY REFERENCES review_areas(practice_area_id) ON DELETE CASCADE,
  decline_subject TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  updated_at TIMESTAMPTZ NOT NULL
);
