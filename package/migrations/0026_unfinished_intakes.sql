-- A staff phone intake that was started and not finished. The entered details are
-- saved before the first charge or core write, and removed when the intake is saved
-- or an admin dismisses it. The card token and the amount are never stored here.
CREATE TABLE call_drafts (
 id TEXT PRIMARY KEY,
 workflow_key TEXT NOT NULL,
 started_by TEXT NOT NULL,
 input_json TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX call_drafts_key ON call_drafts(workflow_key);
CREATE INDEX call_drafts_updated ON call_drafts(updated_at);

-- Who dismissed an unfinished intake, and when. No caller details are stored.
CREATE TABLE call_draft_dismissals (
 id TEXT PRIMARY KEY,
 workflow_key TEXT NOT NULL,
 dismissed_by TEXT NOT NULL,
 dismissed_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX call_draft_dismissals_key ON call_draft_dismissals(workflow_key);

-- The key of a public lead's current calendar create request. A lead with no row
-- uses its first key, <lead id>:event. Removing an abandoned booking from the
-- calendar saves a new key here, so a returning client gets a new event.
CREATE TABLE lead_calendar_keys (
 lead_id TEXT PRIMARY KEY REFERENCES leads (id) ON DELETE RESTRICT,
 event_key TEXT NOT NULL
);

-- Who removed an abandoned public booking from the calendar, and when.
CREATE TABLE lead_calendar_removals (
 id TEXT PRIMARY KEY,
 lead_id TEXT NOT NULL REFERENCES leads (id) ON DELETE RESTRICT,
 calendar_event_id TEXT NOT NULL,
 removed_by TEXT NOT NULL,
 removed_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX lead_calendar_removals_lead ON lead_calendar_removals(lead_id);

-- What an admin recorded, after checking LawPay, for a built-in LawPay card attempt
-- that never got a final answer: no_charge or charged, by whom and when. One row per
-- attempt. No card details are stored.
CREATE TABLE card_resolutions (
 id TEXT PRIMARY KEY,
 intent_id TEXT NOT NULL,
 workflow_key TEXT NOT NULL,
 outcome TEXT NOT NULL,
 transaction_id TEXT NOT NULL,
 amount_cents INTEGER NOT NULL,
 resolved_by TEXT NOT NULL,
 resolved_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX card_resolutions_intent ON card_resolutions(intent_id);
CREATE INDEX card_resolutions_key ON card_resolutions(workflow_key);

-- A LawPay transaction an admin confirmed as the charge of one intake. A transaction
-- belongs to one intake only, and an intake has one confirmed charge.
CREATE TABLE card_confirmed_charges (
 transaction_id TEXT PRIMARY KEY,
 workflow_key TEXT NOT NULL,
 intent_id TEXT NOT NULL
);
CREATE UNIQUE INDEX card_confirmed_charges_key ON card_confirmed_charges(workflow_key);
