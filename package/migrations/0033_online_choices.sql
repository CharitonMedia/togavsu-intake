-- What a visitor can pick before the questions start, when one kind of help can mean several
-- questionnaires. The order is the firm's.
CREATE TABLE online_choices (
  id TEXT PRIMARY KEY,
  practice_area_id TEXT NOT NULL,
  label TEXT NOT NULL,
  about TEXT NOT NULL DEFAULT '',
  form_id TEXT NOT NULL REFERENCES forms(id) ON DELETE RESTRICT,
  place INTEGER NOT NULL,
  updated_by TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX online_choices_area_idx ON online_choices (practice_area_id, place);
-- The part of a questionnaire the client was last on, so they can pick up there.
CREATE TABLE form_send_places (
  send_id TEXT PRIMARY KEY REFERENCES form_sends(id) ON DELETE RESTRICT,
  at_screen TEXT NOT NULL
);
