-- Caller input is checked separately from server-derived request values.
-- Old unowned snapshots stay read-only for upgrade recovery.
CREATE TABLE retry_requests (
 principal TEXT NOT NULL,
 method TEXT NOT NULL,
 path TEXT NOT NULL,
 idempotency_key TEXT NOT NULL,
 input_sha256 TEXT NOT NULL,
 derived_json TEXT NOT NULL,
 PRIMARY KEY (principal, method, path, idempotency_key)
);
CREATE TABLE retry_workflows (
 workflow_key TEXT PRIMARY KEY,
 principal TEXT NOT NULL,
 input_sha256 TEXT NOT NULL
);
-- Payment decisions precede authorization; the opening date precedes records.
CREATE TABLE continuation_decisions (
 workflow_key TEXT PRIMARY KEY,
 payment_method TEXT NOT NULL,
 provider_module_id TEXT NOT NULL,
 amount_cents INTEGER NOT NULL
);
CREATE TABLE continuation_openings (
 workflow_key TEXT PRIMARY KEY,
 opened_on DATE NOT NULL
);
-- New leads are marked atomically at creation. Unmarked existing workflows
-- receive a one-time historical opening date on first read.
CREATE TABLE continuation_births (
 workflow_key TEXT PRIMARY KEY
);
