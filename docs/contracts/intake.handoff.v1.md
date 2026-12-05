# intake.handoff.v1

Hands a phone call to the intake module so staff can start a lead with the caller's number. Same transport,
envelope, error codes and test fixture rules as README.md. One provider per firm.

| Role | Module | Manifest |
| --- | --- | --- |
| Provider | intake | `provides: [{contract: intake.handoff.v1}]`, scope `contracts:provide` |
| Consumer | phone | `consumes: [{contract: intake.handoff.v1}]`, scope `contracts:call` |

The admin approves the link on the Modules tab. Calls carry the staff viewer's context token; the provider
refuses with `not_allowed` when that viewer may not create intake leads.

## Operations the provider serves

- **start_from_call**
  `{ "call_id": "<phone call id, opaque>", "phone_number": "<E.164>", "contact_id": "<core id or null>",
  "matter_id": "<core id or null>" }`
  returns `{ "lead_id": "<opaque>", "phone_number": "<E.164, echoed>", "created": true|false,
  "navigate": { "module": "intake", "tab": "<staff tab id>", "params": { "lead": "<lead_id>" } } }`.
  The same `call_id` always returns the same lead (`created` false on repeats), and a repeat never makes a
  second lead. `phone_number` must be E.164; otherwise `invalid_input`. The lead starts with the number
  filled in and nothing else the provider did not receive. `navigate` names a staff tab the intake
  manifest declares, with only params that tab declares; the phone frame passes it to the core's
  `togavsu:navigate`, which allows it because the two modules are linked by this contract (core update 2i).

## Events

None.

## Errors added by this contract

None beyond README.md.
