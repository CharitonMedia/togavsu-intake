-- Phone intake, public leads, bookings, uploads and received events.
CREATE TABLE leads (
  id TEXT PRIMARY KEY,
  contact_id TEXT REFERENCES core.contacts (id) ON DELETE RESTRICT,
  nonce TEXT UNIQUE,
  paid BOOLEAN NOT NULL DEFAULT FALSE,
  matter_id TEXT REFERENCES core.matters (id) ON DELETE RESTRICT,
  conflict_hits_json TEXT NOT NULL DEFAULT '[]',
  fee_status TEXT NOT NULL DEFAULT 'fee due',
  source TEXT NOT NULL,
  step_reached TEXT NOT NULL,
  consent_version TEXT NOT NULL DEFAULT '',
  consent_ip TEXT NOT NULL DEFAULT '',
  consent_user_agent TEXT NOT NULL DEFAULT '',
  amount_cents INTEGER,
  practice_area_id TEXT,
  payload_json TEXT NOT NULL DEFAULT '{}',
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE intake_calls (
  id TEXT PRIMARY KEY,
  contact_id TEXT NOT NULL REFERENCES core.contacts (id) ON DELETE RESTRICT,
  matter_id TEXT REFERENCES core.matters (id) ON DELETE RESTRICT,
  practice_area_id TEXT NOT NULL,
  referral_source TEXT NOT NULL DEFAULT '',
  situation TEXT NOT NULL DEFAULT '',
  emergency BOOLEAN NOT NULL DEFAULT FALSE,
  payment_method TEXT NOT NULL DEFAULT '',
  payment_id TEXT REFERENCES core.payments (id) ON DELETE RESTRICT,
  payment_decline_json TEXT NOT NULL DEFAULT '',
  calendar_event_id TEXT REFERENCES core.calendar_events (id) ON DELETE RESTRICT,
  call_notes TEXT NOT NULL DEFAULT '',
  portal_email TEXT NOT NULL DEFAULT '',
  portal_status TEXT NOT NULL DEFAULT '',
  force_matter BOOLEAN NOT NULL DEFAULT FALSE,
  conflict_hits_json TEXT NOT NULL DEFAULT '[]',
  idempotency_key TEXT NOT NULL UNIQUE,
  created_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE bookings (
  id TEXT PRIMARY KEY,
  lead_id TEXT REFERENCES leads (id) ON DELETE RESTRICT,
  intake_call_id TEXT REFERENCES intake_calls (id) ON DELETE RESTRICT,
  matter_id TEXT REFERENCES core.matters (id) ON DELETE RESTRICT,
  calendar_event_id TEXT NOT NULL REFERENCES core.calendar_events (id) ON DELETE RESTRICT,
  format TEXT NOT NULL,
  starts_at TIMESTAMPTZ NOT NULL,
  duration_minutes INTEGER NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);

CREATE UNIQUE INDEX bookings_event_idx ON bookings (calendar_event_id);

CREATE TABLE uploads (
  id TEXT PRIMARY KEY,
  send_id TEXT NOT NULL REFERENCES form_sends (id) ON DELETE RESTRICT,
  file_id TEXT NOT NULL REFERENCES core.files (id) ON DELETE RESTRICT,
  question_id TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX uploads_send_idx ON uploads (send_id);

CREATE TABLE received_events (
  id TEXT PRIMARY KEY,
  action TEXT NOT NULL,
  record_type TEXT NOT NULL,
  record_id TEXT NOT NULL,
  matter_id TEXT,
  payload_json TEXT NOT NULL,
  received_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE public_rate_hits (
  id TEXT PRIMARY KEY,
  ip TEXT NOT NULL,
  hit_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX public_rate_hits_ip_idx ON public_rate_hits (ip, hit_at);

CREATE TABLE slot_holds (
 owner TEXT PRIMARY KEY,
 starts_at TIMESTAMPTZ NOT NULL,
 ends_at TIMESTAMPTZ NOT NULL,
 expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX slot_holds_start_idx ON slot_holds (starts_at);
CREATE TABLE call_progress (
 idempotency_key TEXT PRIMARY KEY,
 contact_id TEXT REFERENCES core.contacts (id) ON DELETE RESTRICT,
 matter_id TEXT REFERENCES core.matters (id) ON DELETE RESTRICT
);
CREATE TABLE card_attempts (
 id TEXT PRIMARY KEY,
 lead_id TEXT NOT NULL REFERENCES leads (id) ON DELETE RESTRICT,
 attempted_at TIMESTAMPTZ NOT NULL,
 succeeded_at TIMESTAMPTZ
);
CREATE INDEX card_attempts_time_idx ON card_attempts (attempted_at);
