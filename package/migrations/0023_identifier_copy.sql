-- The SSN answer last copied to the client contact's core identifier, as its sealed
-- answer JSON, so a changed answer copies again and an unchanged one does not.
CREATE TABLE identifier_copies (
  send_id TEXT PRIMARY KEY REFERENCES form_sends (id) ON DELETE RESTRICT,
  sealed_answer TEXT NOT NULL,
  copied_at TIMESTAMPTZ NOT NULL
);
