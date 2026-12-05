-- Only outbound non-secret request data. Never store headers or hosted tokens.
-- Keep the first body for the lifetime of its core idempotency key.
CREATE TABLE fixed_requests (
 method TEXT NOT NULL,
 path TEXT NOT NULL,
 idempotency_key TEXT NOT NULL,
 body_json TEXT NOT NULL,
 PRIMARY KEY (method, path, idempotency_key)
);

-- Bind server-derived continuation terms before payment or core record writes.
CREATE TABLE continuation_terms (
 workflow_key TEXT PRIMARY KEY,
 opened_on DATE NOT NULL,
 payment_method TEXT NOT NULL,
 provider_module_id TEXT NOT NULL,
 amount_cents INTEGER NOT NULL
);
