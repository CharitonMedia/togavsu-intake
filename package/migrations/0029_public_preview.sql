-- An admin's walk through the public intake pages. It is never a lead: nothing here
-- reaches a list, a count, a watch or the core, and each row goes after a day.
CREATE TABLE public_previews (
  nonce TEXT PRIMARY KEY,
  created_by TEXT NOT NULL,
  step_reached TEXT NOT NULL,
  practice_area_id TEXT NOT NULL DEFAULT '',
  payload_json TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);
