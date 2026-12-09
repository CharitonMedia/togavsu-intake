-- Public portal outcomes stay visible even when the optional permission or the
-- public invitation operation is unavailable. No credentials are stored here.
CREATE TABLE lead_portal_access (
 lead_id TEXT PRIMARY KEY REFERENCES leads (id) ON DELETE RESTRICT,
 portal_status TEXT NOT NULL,
 portal_reason TEXT NOT NULL DEFAULT ''
);

-- One durable confirmation request per booking. A lost response replays exactly
-- the same body and key through sendModuleMail. The core resolves recipients.
CREATE TABLE booking_confirmations (
 calendar_event_id TEXT PRIMARY KEY REFERENCES core.calendar_events (id) ON DELETE RESTRICT,
 request_json TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'not_yet',
 reason TEXT NOT NULL DEFAULT ''
);

CREATE TABLE lead_contact_details (
 lead_id TEXT PRIMARY KEY REFERENCES leads (id) ON DELETE RESTRICT,
 address_status TEXT NOT NULL,
 address_reason TEXT NOT NULL DEFAULT ''
);
