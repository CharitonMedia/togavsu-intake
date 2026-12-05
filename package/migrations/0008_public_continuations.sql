-- Preserve event identity before the booking insert and the original create body
-- before the core call, including when its successful response is lost.
CREATE TABLE lead_calendar_events (
 lead_id TEXT PRIMARY KEY REFERENCES leads (id) ON DELETE RESTRICT,
 calendar_event_id TEXT REFERENCES core.calendar_events (id) ON DELETE RESTRICT,
 starts_at TIMESTAMPTZ NOT NULL,
 ends_at TIMESTAMPTZ NOT NULL,
 move_starts_at TIMESTAMPTZ,
 move_ends_at TIMESTAMPTZ,
 move_key TEXT NOT NULL DEFAULT ''
);
-- Staff resolve the alert, without changing the receipt or claiming payment.
CREATE TABLE approval_resolutions (
 lead_id TEXT PRIMARY KEY REFERENCES leads (id) ON DELETE RESTRICT,
 resolved_by TEXT NOT NULL,
 resolved_at TIMESTAMPTZ NOT NULL
);
