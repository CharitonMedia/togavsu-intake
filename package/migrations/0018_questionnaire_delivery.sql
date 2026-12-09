CREATE TABLE form_archives (
  form_id TEXT PRIMARY KEY REFERENCES forms(id) ON DELETE RESTRICT,
  archived_at TIMESTAMPTZ NOT NULL
);
-- A durable request identity makes retries and double clicks return the same send.
CREATE TABLE questionnaire_requests (
  request_key TEXT PRIMARY KEY,
  send_id TEXT NOT NULL UNIQUE REFERENCES form_sends(id) ON DELETE RESTRICT,
  request_digest TEXT NOT NULL,
  delivery_message TEXT NOT NULL DEFAULT ''
);
