-- A hand-over of an unfinished intake that Intake asked core for and has not saved yet.
-- Written before the request to core, removed in the transaction that changes the
-- owner. If Intake stops in between, the next try reads this row and finishes the job.
-- No caller details or credentials are stored.
CREATE TABLE adoption_attempts (
 workflow_key TEXT NOT NULL REFERENCES retry_workflows(workflow_key) ON DELETE RESTRICT,
 from_principal TEXT NOT NULL,
 to_principal TEXT NOT NULL,
 started_at TIMESTAMPTZ NOT NULL,
 PRIMARY KEY (workflow_key, to_principal)
);
