-- Only one-way hosted-token fingerprints are kept for declined-token replay.
-- Approved financial identities and amounts never rotate.
CREATE TABLE card_tokens (
 workflow_key TEXT PRIMARY KEY REFERENCES card_intents (workflow_key) ON DELETE RESTRICT,
 token_sha256 TEXT NOT NULL
);
CREATE TABLE card_declines (
 intent_id TEXT PRIMARY KEY,
 workflow_key TEXT NOT NULL REFERENCES card_intents (workflow_key) ON DELETE RESTRICT,
 token_sha256 TEXT NOT NULL,
 result_json TEXT NOT NULL,
 attempted_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX card_declines_workflow_idx ON card_declines (workflow_key, token_sha256);
