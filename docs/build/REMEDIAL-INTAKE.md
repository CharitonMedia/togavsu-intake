# Intake release-blocker implementation

Task ID: `b3-remedial-intake`. The locked task contract in the trusted Togavsu core registry is authoritative. This PR implements the three documented release blockers; it is not a planning-only PR.

## Acceptance

- **MOD-INT-01 — Safe workflow adoption.** When an incomplete staff workflow has already written core records, a different verified firm staff user can adopt it after the existing contact/matter visibility checks. Intake calls the core `adoptIntakeWorkflow` operation with the original owner and exact saved request identities before changing local ownership. It then updates `retry_workflows`, `retry_requests` principal ownership and adoption audit consistently. If core refuses, local ownership remains unchanged.
- **MOD-INT-02 — Duplicate-safe recovery.** After adoption, retrying saved work under the new verified viewer replays original core results without duplicate contacts, phones, emails, addresses, matters, parties, events, notes, portal access or payment records. Identical input replays; changed input conflicts. A card payment is never charged again.
- **MOD-INT-03 — Pro-bono matter state.** Phone/staff matter creation sends `pro_bono=true` whenever `billing_type=pro_bono`; core readback returns true. Other billing types do not set the flag.
- **MOD-INT-04 — Public address creation.** Public intake creates the contact address through `createContactAddress` using the declared public operation. Successful submission persists the address and records `address_status=made`. Genuine failures retain the lead address and create an actionable follow-up without losing the submission.
- **MOD-INT-05 — Close documented limitations.** Remove `retry.workflow_adoption_after_writes`, `phone.matter_pro_bono_flag` and `public.contact_address_write` from `package/pending.yaml` only after the corresponding core integration tests pass. Full PostgreSQL-backed Intake CI, package validation and release manifest checks pass.

## Dependencies and safeguards

- Depends on core PR #415 and its locked API contract.
- Preserve original request digests and idempotency keys.
- Do not re-run payment capture or duplicate any completed side effect.
- No live client data, release publication or deployment in this PR.
- No skipped or deleted tests. Keep this PR draft until implementation and independent checkpoint are complete.
