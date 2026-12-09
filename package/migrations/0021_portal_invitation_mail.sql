-- Account creation and invitation delivery are separate core outcomes.
-- Store only delivery status, never account credentials or invitation content.
CREATE TABLE lead_portal_delivery (
 lead_id TEXT PRIMARY KEY REFERENCES leads (id) ON DELETE RESTRICT,
 mail_status TEXT NOT NULL
);
