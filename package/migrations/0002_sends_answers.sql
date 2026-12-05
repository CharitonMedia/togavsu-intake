-- Questionnaire sends and answers. Masked values are sealed ciphertext only.
CREATE TABLE form_sends (
  id TEXT PRIMARY KEY,
  matter_id TEXT NOT NULL REFERENCES core.matters (id) ON DELETE RESTRICT,
  contact_id TEXT NOT NULL REFERENCES core.contacts (id) ON DELETE RESTRICT,
  form_version_id TEXT NOT NULL REFERENCES form_versions (id) ON DELETE RESTRICT,
  state TEXT NOT NULL,
  track_id TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL,
  submitted_at TIMESTAMPTZ,
  updated_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX form_sends_matter_idx ON form_sends (matter_id);

CREATE TABLE answers (
  id TEXT PRIMARY KEY,
  send_id TEXT NOT NULL REFERENCES form_sends (id) ON DELETE RESTRICT,
  question_id TEXT NOT NULL,
  state TEXT NOT NULL,
  value_json TEXT NOT NULL DEFAULT '',
  sealed BOOLEAN NOT NULL DEFAULT FALSE,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL,
  UNIQUE (send_id, question_id)
);

CREATE TABLE answer_edits (
  id TEXT PRIMARY KEY,
  answer_id TEXT NOT NULL REFERENCES answers (id) ON DELETE RESTRICT,
  old_value_json TEXT NOT NULL,
  new_value_json TEXT NOT NULL,
  editor_role TEXT NOT NULL,
  editor_user_id TEXT,
  created_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX answer_edits_answer_idx ON answer_edits (answer_id);
