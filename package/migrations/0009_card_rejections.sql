-- Core authorize refusals are local failed attempts, never processor receipts.
-- Keep their token fingerprints so retries cannot authorize a used token again.
CREATE TABLE card_rejections (
 intent_id TEXT PRIMARY KEY,
 workflow_key TEXT NOT NULL REFERENCES card_intents (workflow_key) ON DELETE RESTRICT,
 token_sha256 TEXT NOT NULL,
 http_status INTEGER NOT NULL,
 code TEXT NOT NULL,
 attempted_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX card_rejections_workflow_idx ON card_rejections (workflow_key, token_sha256);
