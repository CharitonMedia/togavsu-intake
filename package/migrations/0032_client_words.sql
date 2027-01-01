-- The firm's own wording on the pages and the email a client sees. A text with no row is
-- Intake's.
CREATE TABLE client_words (
  word_key TEXT PRIMARY KEY,
  words TEXT NOT NULL,
  updated_by TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);

-- How a practice area reads as a choice online: its name in plain words, a few words about
-- it, where it stands in the list, whether it asks for the other party, and whether it is
-- offered at all.
CREATE TABLE client_areas (
  practice_area_id TEXT PRIMARY KEY,
  title TEXT NOT NULL DEFAULT '',
  about TEXT NOT NULL DEFAULT '',
  place INTEGER NOT NULL DEFAULT 0,
  other_party BOOLEAN NOT NULL DEFAULT FALSE,
  hidden BOOLEAN NOT NULL DEFAULT FALSE,
  updated_by TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
