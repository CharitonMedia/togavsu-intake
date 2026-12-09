-- Form writes and their replay results commit together.
CREATE TABLE form_requests (
  request_key TEXT PRIMARY KEY,
  request_digest TEXT NOT NULL,
  result_json TEXT
);

CREATE INDEX form_sends_contact_idx ON form_sends (contact_id);
