-- Last successfully sent video fields and the applied move request. Keeping the
-- pending move separate lets a lost response replay its original idempotency key
-- before comparing staff edits against intake's last values.
CREATE TABLE lead_calendar_video_state (
 lead_id TEXT PRIMARY KEY REFERENCES leads (id) ON DELETE RESTRICT,
 last_json TEXT NOT NULL,
 applied_update_key TEXT NOT NULL DEFAULT ''
);
