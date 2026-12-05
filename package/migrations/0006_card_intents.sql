-- No hosted token or card data: only financial identity and the core receipt.
CREATE TABLE card_intents (
 workflow_key TEXT PRIMARY KEY,
 intent_id TEXT NOT NULL UNIQUE,
 provider_module_id TEXT NOT NULL,
 request_sha256 TEXT NOT NULL,
 amount_cents INTEGER NOT NULL,
 result_json TEXT NOT NULL DEFAULT '',
 -- Reservation state precedes the core payment; intake_calls links the recorded payment.
 recording_json TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL
);
