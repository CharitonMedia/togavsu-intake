-- Practice areas where the firm reads a person's case before it offers a time. That
-- consultation is free. The texts are the firm's own; an empty one uses Intake's words.
CREATE TABLE review_areas (
  practice_area_id TEXT PRIMARY KEY,
  form_id TEXT NOT NULL REFERENCES forms(id) ON DELETE RESTRICT,
  intro TEXT NOT NULL DEFAULT '',
  received TEXT NOT NULL DEFAULT '',
  invitation TEXT NOT NULL DEFAULT '',
  decline TEXT NOT NULL DEFAULT '',
  updated_by TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);

-- One person's case. Masked answers in answers_json are sealed, and go when the firm
-- declines. Only the hash of the link that lets the person pick a time is kept.
CREATE TABLE case_reviews (
  lead_id TEXT PRIMARY KEY REFERENCES leads(id) ON DELETE RESTRICT,
  form_version_id TEXT NOT NULL REFERENCES form_versions(id) ON DELETE RESTRICT,
  answers_json TEXT NOT NULL DEFAULT '{}',
  state TEXT NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  conflicts_json TEXT NOT NULL DEFAULT '[]',
  link_hash TEXT UNIQUE,
  link_expires_at TIMESTAMPTZ,
  mail_status TEXT NOT NULL DEFAULT '',
  decided_by TEXT NOT NULL DEFAULT '',
  decided_at TIMESTAMPTZ,
  submitted_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX case_reviews_state_idx ON case_reviews(state, submitted_at);
