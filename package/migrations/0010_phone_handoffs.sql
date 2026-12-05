-- Call ids belong to the phone consumer; keep them opaque and unique forever.
CREATE TABLE phone_handoffs (
 call_id TEXT PRIMARY KEY,
 lead_id TEXT NOT NULL UNIQUE REFERENCES leads (id) ON DELETE RESTRICT
);
CREATE TABLE handoff_requests (
 request_id TEXT PRIMARY KEY,
 result_json TEXT NOT NULL
);
