-- A document a client is sending in parts. The bytes are in the core's own upload; this
-- row ties that upload to one question of one questionnaire and to who started it.
CREATE TABLE upload_parts (
  upload_id TEXT PRIMARY KEY,
  send_id TEXT NOT NULL REFERENCES form_sends (id) ON DELETE CASCADE,
  question_id TEXT NOT NULL,
  file_name TEXT NOT NULL,
  size_bytes BIGINT NOT NULL,
  received_bytes BIGINT NOT NULL DEFAULT 0,
  created_by TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);
