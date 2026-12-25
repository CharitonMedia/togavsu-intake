-- A hand-over of one saved request that Intake asked core for and has not saved yet.
-- The video link update is keyed by its calendar event, not by an intake, so it has no
-- row in retry_workflows for adoption_attempts to point at. Written before the request
-- to core, removed in the transaction that moves the saved request. If Intake stops in
-- between, the next try reads this row and finishes the job, whoever makes it.
-- No caller details or credentials are stored.
CREATE TABLE request_adoption_attempts (
 method TEXT NOT NULL,
 path TEXT NOT NULL,
 idempotency_key TEXT NOT NULL,
 from_principal TEXT NOT NULL,
 to_principal TEXT NOT NULL,
 started_at TIMESTAMPTZ NOT NULL,
 PRIMARY KEY (method, path, idempotency_key, to_principal)
);
