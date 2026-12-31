-- A questionnaire brought over from the portal the firm used before, by its old id, so
-- the same history sent again adds nothing.
CREATE TABLE questionnaire_history (
  source_id TEXT PRIMARY KEY,
  send_id TEXT NOT NULL UNIQUE REFERENCES form_sends (id) ON DELETE RESTRICT,
  created_at TIMESTAMPTZ NOT NULL
);
