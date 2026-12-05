-- Short transactions claim work; no database connection spans a core call.
CREATE TABLE call_claims (
 idempotency_key TEXT PRIMARY KEY
);
CREATE TABLE outage_alerts (
 id TEXT PRIMARY KEY,
 claimed_at TIMESTAMPTZ NOT NULL
);
