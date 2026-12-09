-- Missing rows identify historical intents whose body shape must be resolved
-- through core's keyed replay. New intents explicitly record their shape.
CREATE TABLE lawpay_charge_shapes (
 intent_id TEXT PRIMARY KEY REFERENCES lawpay_charges (intent_id) ON DELETE RESTRICT,
 expected_amount_sent BOOLEAN NOT NULL
);

-- Unknown mail delivery must replay the same request until core answers.
-- Only a definite non-delivery permits changed portal text and a new mail key.
CREATE TABLE confirmation_delivery (
 calendar_event_id TEXT PRIMARY KEY REFERENCES booking_confirmations (calendar_event_id) ON DELETE RESTRICT,
 portal_outcome TEXT NOT NULL DEFAULT '',
 delivery_uncertain BOOLEAN NOT NULL DEFAULT true,
 request_revision INTEGER NOT NULL DEFAULT 0
);

-- A price reset can follow another pre-charge refusal. Preserve that refusal
-- and its token history while marking the current intent for key rotation.
CREATE TABLE card_fee_resets (
 intent_id TEXT PRIMARY KEY,
 workflow_key TEXT NOT NULL REFERENCES card_intents (workflow_key) ON DELETE RESTRICT
);
