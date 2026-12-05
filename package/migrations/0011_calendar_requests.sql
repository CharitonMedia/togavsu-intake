-- Preserve the complete create request, including video, across response loss.
-- Old continuations retain their original pre-2i request when no row exists here.
CREATE TABLE lead_calendar_requests (
 lead_id TEXT PRIMARY KEY REFERENCES leads (id) ON DELETE RESTRICT,
 create_json TEXT NOT NULL,
 update_json TEXT NOT NULL DEFAULT '',
 update_key TEXT NOT NULL DEFAULT ''
);

-- Bind omitted staff format/attorney choices before payment, so a retry keeps
-- the same event request even if the firm's defaults or calendar markers change.
CREATE TABLE call_booking_choices (
 workflow_key TEXT PRIMARY KEY,
 format TEXT NOT NULL,
 attorney_user_id TEXT REFERENCES core.users (id) ON DELETE RESTRICT
);
