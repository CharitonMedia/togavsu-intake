-- More a firm can set for a practice area whose cases it reads first: the email that says a
-- case arrived, and which answers tell staff when a person's own deadline runs out. The
-- rules are one to a line, such as "Regional Office = 1 year".
CREATE TABLE review_area_details (
  practice_area_id TEXT PRIMARY KEY REFERENCES review_areas(practice_area_id) ON DELETE CASCADE,
  arrival TEXT NOT NULL DEFAULT '',
  deadline_date TEXT NOT NULL DEFAULT '',
  deadline_kind TEXT NOT NULL DEFAULT '',
  deadline_rules TEXT NOT NULL DEFAULT '',
  updated_at TIMESTAMPTZ NOT NULL
);
