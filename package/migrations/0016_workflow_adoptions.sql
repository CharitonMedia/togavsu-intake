-- Ownership changes and their audit commit atomically.
-- No caller details or credentials are stored.
CREATE TABLE workflow_adoptions (
 id TEXT PRIMARY KEY,
 workflow_key TEXT NOT NULL REFERENCES retry_workflows(workflow_key) ON DELETE RESTRICT,
 from_principal TEXT NOT NULL,
 to_principal TEXT NOT NULL,
 adopted_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX workflow_adoptions_key ON workflow_adoptions(workflow_key);
