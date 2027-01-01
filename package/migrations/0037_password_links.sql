-- The one-use address where someone the firm approved chooses their own portal password once
-- they have picked a time. It is sealed, and goes once they have a password or it runs out.
CREATE TABLE lead_password_links (
  lead_id TEXT PRIMARY KEY REFERENCES leads(id) ON DELETE RESTRICT,
  sealed TEXT NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL
);
