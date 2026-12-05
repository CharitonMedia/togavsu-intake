-- Form definitions and versions. Answers keep the version they were given on.
CREATE TABLE forms (
  id TEXT PRIMARY KEY,
  slug TEXT NOT NULL UNIQUE,
  title TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE form_versions (
  id TEXT PRIMARY KEY,
  form_id TEXT NOT NULL REFERENCES forms (id) ON DELETE RESTRICT,
  version_number INTEGER NOT NULL,
  definition_json TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  UNIQUE (form_id, version_number)
);

CREATE TABLE triage_maps (
  id TEXT PRIMARY KEY,
  form_version_id TEXT NOT NULL REFERENCES form_versions (id) ON DELETE RESTRICT,
  option_value TEXT NOT NULL,
  track_ids_json TEXT NOT NULL,
  UNIQUE (form_version_id, option_value)
);

CREATE TABLE disqualifier_rules (
  id TEXT PRIMARY KEY,
  form_version_id TEXT NOT NULL REFERENCES form_versions (id) ON DELETE RESTRICT,
  field_id TEXT NOT NULL,
  op TEXT NOT NULL,
  value_json TEXT NOT NULL,
  message TEXT NOT NULL
);
