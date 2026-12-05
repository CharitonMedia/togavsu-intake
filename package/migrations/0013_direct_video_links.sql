-- The linked-provider decision precedes calendar creation and survives retries.
-- A direct booking omits video automation so phone cannot create a second link.
CREATE TABLE calendar_link_choices (
 workflow_key TEXT PRIMARY KEY,
 direct BOOLEAN NOT NULL
);
CREATE TABLE calendar_direct_links (
 calendar_event_id TEXT PRIMARY KEY REFERENCES core.calendar_events (id) ON DELETE RESTRICT,
 request_json TEXT NOT NULL,
 join_url TEXT NOT NULL DEFAULT ''
);
