-- The SSN answer last copied to each client contact's core identifier, as its sealed
-- answer JSON and freshness timestamp, so a newer answer copies again while reading an
-- older questionnaire send never overwrites a newer identifier.
CREATE TABLE identifier_copies (
  contact_id TEXT PRIMARY KEY REFERENCES core.contacts (id) ON DELETE RESTRICT,
  send_id TEXT NOT NULL REFERENCES form_sends (id) ON DELETE RESTRICT,
  answer_updated_at TIMESTAMPTZ NOT NULL,
  sealed_answer TEXT NOT NULL,
  copied_at TIMESTAMPTZ NOT NULL
);
