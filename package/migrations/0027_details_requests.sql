-- A firm's request for details is kept so the client's portal can show it, and is
-- answered when the client resubmits the questionnaire on the matter.
CREATE TABLE details_requests (
  id TEXT PRIMARY KEY,
  matter_id TEXT NOT NULL REFERENCES core.matters (id) ON DELETE RESTRICT,
  contact_id TEXT NOT NULL REFERENCES core.contacts (id) ON DELETE RESTRICT,
  request_key TEXT NOT NULL,
  message TEXT NOT NULL,
  requested_by TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  answered_at TIMESTAMPTZ,
  UNIQUE (request_key, matter_id, contact_id)
);

CREATE INDEX details_requests_matter_idx ON details_requests (matter_id);
CREATE INDEX details_requests_contact_idx ON details_requests (contact_id);
