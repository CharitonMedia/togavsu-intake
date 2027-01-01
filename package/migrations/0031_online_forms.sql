-- The questionnaire an online visitor answers, by the kind of help they asked for. The
-- row with no practice area is for every area that has none of its own.
CREATE TABLE online_forms (
  practice_area_id TEXT PRIMARY KEY,
  form_id TEXT NOT NULL REFERENCES forms(id) ON DELETE RESTRICT,
  updated_by TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
