-- Built-in LawPay charges go through the core's operating fee path. Each intent
-- keeps the fee type and contact it was first sent with, so a replay sends the
-- same request. No hosted token or card data is stored.
CREATE TABLE lawpay_charges (
 intent_id TEXT PRIMARY KEY,
 workflow_key TEXT NOT NULL REFERENCES card_intents (workflow_key) ON DELETE RESTRICT,
 fee_type TEXT NOT NULL CHECK (fee_type IN ('standard_consultation', 'emergency_consultation')),
 contact_id TEXT REFERENCES core.contacts (id) ON DELETE RESTRICT,
 created_at TIMESTAMPTZ NOT NULL
);

-- The core keeps a pre-matter LawPay receipt in its billing store, outside
-- core.payments, so the call links it by id without a core foreign key.
CREATE TABLE operating_receipts (
 intake_call_id TEXT PRIMARY KEY REFERENCES intake_calls (id) ON DELETE RESTRICT,
 operating_payment_id TEXT NOT NULL UNIQUE
);
