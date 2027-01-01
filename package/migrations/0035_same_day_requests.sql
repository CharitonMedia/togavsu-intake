-- People who asked to meet the same day, where the firm approves those visits itself. An
-- approval is good for that one day, and only the hash of the emailed link is kept.
CREATE TABLE same_day_requests (
  lead_id TEXT PRIMARY KEY REFERENCES leads(id) ON DELETE RESTRICT,
  state TEXT NOT NULL,
  link_hash TEXT UNIQUE,
  link_expires_at TIMESTAMPTZ,
  mail_status TEXT NOT NULL DEFAULT '',
  decided_by TEXT NOT NULL DEFAULT '',
  decided_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX same_day_requests_state_idx ON same_day_requests(state, created_at);
