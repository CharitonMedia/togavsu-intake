# Intake module specification

Module id `intake`, repository CharitonMedia/togavsu-intake. This is this module's part of the Togavsu modules PRD, batch 2, approved by Patrick on 2026-11-16, with the owner-approved 2026-11-24 core 2i integration notes below. The full PRD is on this repository's `reference` branch. Where this file and any other source differ, this file wins.

## 7. Intake (intake)

### 7.1 Purpose

Takes in new matters: staff phone intake, a public intake flow on the firm's site, and questionnaires sent to clients with uploads. The firm builds its own forms. The module ships one general firm intake questionnaire and no firm's own practice-specific questionnaires.

### 7.2 Kept from Unified

- **Phone intake on one form:** caller (first, last, email, phone required), matter details (practice area, referral source, situation up to a length setting, Emergency checkbox), appointment (date and time chips, format in person, video or telephone), payment (card through the payment processor, check, cash, waived returning client, pro bono) and call notes.
- **The duplicate guard before any write:** a contact matched by email or E.164 phone. None makes a new contact, one reuses it, more than one answers 409 ambiguous_contact with a picker. A matter in the same practice area opened or closed within a setting's days (90) answers 409 existing_matter with attach or force; a forced one logs an event.
- **One logical write:** contact, phone, matter, client party, payment, calendar event and timeline event, with the core's bulk and idempotency keys so a retry never doubles anything. A declined card leaves a record of the decline and writes no matter. The portal account is made after the matter exists, and its failure never undoes a paid matter.
- **The public flow:** orientation, triage, booking, payment and questionnaire, with HMAC step tokens, per-IP limits, the lead recorded before payment, terms consent stored with version, IP and user agent, the slot checked again before payment, and the amount set and verified on the server. Website visitors aren't signed in, so they don't upload: the public questionnaire leaves out every document question (and any repeating group or screen that held nothing else), a required one never blocks a visitor, and the page tells the visitor to bring documents to the consultation or call the firm. Signed-in clients and staff keep the file picker.
- **Forms:** tracks, screens and fields with conditions; triage that maps a pick to one or more tracks and merges shared screens; disqualifier rules that flag and never block; one answer row per matter and question; autosave; edits audited with old and new value and the editor's role; submit validates and the form stays editable; masked SSN.
- **Uploads:** PDF, JPG and PNG by default, size limit setting (10 MB), checked by extension, MIME and magic bytes. Each upload is a core file on the matter, visible to the client, and the client can delete their own.
- **Booking rules,** each a setting: standard consults from the 5th business day out to 34 days, 30 minutes; emergency consults from now to 4 days, 60 minutes; no weekends or federal holidays; a 15-minute grid; an all-day calendar entry with the firm's chosen title marks a video-only day.
- **Lessons kept as rules:** record the lead before payment; never trust an amount from the browser; lock submit against a double charge; day strings in the firm's zone; the consult event links to the matter; a track change after booking is audited; never re-parse decoded JSON (SSN leading zeros); triage asks about the client's situation in plain words, because clients know the shape of their problem, not its name.

### 7.3 Screens

- **Phone intake:** staff page and quick create New intake call.
- **Intake list:** home tab with leads, submitted questionnaires and flagged answers.
- **Matter tab Questionnaires:** sent forms, progress (answered of total per screen), answers with edit history, flags, Send another, and request details from the client.
- **Form editor (admin):** tracks, screens, fields, conditions, triage map, disqualifier rules, and a preview as staff, client and public.
- **Public pages:** /p/intake/start and the steps after it (CORE-32).
- **Client pages:** the questionnaire through client-portal's slot.
- **Widget:** New intake this week.

### 7.4 Behavior

- **Forms are data.** A form is a versioned definition in mod_intake built on the forms kit (CORE-33). Editing a form makes a new version; answers already given keep the version they were given on.
- **The general firm intake questionnaire** ships as the seed form, written new and firm-neutral: about you, contact details, other people involved (for the conflict check), what happened and when, deadlines and court dates you know of, documents you have (upload), how you heard about us, and consent. It holds no firm name, fee, town, attorney, notary or practice-specific question. The firm edits or copies it.
- **No veterans evaluations and no estate planning questionnaires** ship with intake. Estate planning questionnaires ship in mo-estate-planning.
- **Conflict check.** Phone intake and the public flow both run the core conflict check on the caller and every other person named, as advisory. Hits show to staff on the intake and never block or show to the public.
- **Payment.** Card payments go through the core's built-in LawPay. A module that provides the contract `processor.payment.v1` would take its place once linked; no module provides it today (lawpay-docuseal provides signatures only). With no card processor available, the card option is hidden and check, cash, waived and pro bono remain.
- **Booking** reads availability from the core calendar (previewAvailableDates and listCalendarEvents) and writes a confirmed calendar event linked to the matter. With the phone module and a meetings provider linked, a video consult gets its meeting link (section 9.4).
- **Fees.** Consultation fees are core settings that the admin sets in Admin > Payments: a standard fee, an emergency fee and a switch that turns charging on or off. Intake reads them and keeps no fee of its own. The client or staff member sees the fee before paying, and the charge goes through only at the price they saw. If the admin changes the fee in between, the charge is refused, nothing is taken, and the form shows the new fee to confirm. With charging off, intake books without payment.
- **Payment outage watch.** No successful card payment while the public flow had payment attempts for a setting's hours (24) notifies the admins.

### 7.5 Data

Schema mod_intake: forms, form_versions, triage_maps, disqualifier_rules, form_sends (matter, contact, form version, state), answers (one row per send and question, state answered, skipped, idk or submitted), answer_edits, uploads (extension of file), leads (contact id, source, step reached, consent record), bookings (calendar event id, format), intake_calls, received_events. Masked answers are sealed through the module secret store; no SSN is ever in plain text in a table, log or event. Published view intake_summary (matter, source, form, submitted at) under views:intake.intake_summary:read.

### 7.6 Permissions, events and settings

- **Required scopes:** contacts:read, contacts:write, matters:read, matters:write, conflicts:read, conflicts:write, calendar:read, calendar:write, files:read, files:write, notes:write, events:read, events:write, settings:read, public_pages:serve.
- **Optional:** contracts:call (payment and meeting links), client_access:write (portal accounts), notifications:write.
- **Events:** subscribes to matter.closed and file.trashed; writes intake.call_taken, intake.lead_recorded, intake.questionnaire_sent, intake.questionnaire_submitted and intake.flagged.
- **Settings:** situation length (500), existing matter window days (90), upload types, upload size, the booking rules, video-day calendar title, payment outage hours (24), public flow on or off (off). Consultation fees and their on/off switch are core settings (section 7.4).

### 7.7 Acceptance

MOD-ITK-01 The package installs, creates mod_intake, shows its scopes, public pages and public operations with reasons; declining a required scope cancels the install.

MOD-ITK-02 Phone intake for a new caller writes contact, phone, matter, client party, calendar event and timeline event; a retry with the same key writes nothing new.

MOD-ITK-03 A caller whose email matches two contacts answers 409 ambiguous_contact with both; picking one reuses it.

MOD-ITK-04 A caller with a same-practice-area matter closed 30 days ago answers 409 existing_matter; force writes a new matter and logs the force.

MOD-ITK-05 A declined fake card writes no matter and leaves a decline record; an approved one writes the payment through the core.

MOD-ITK-06 A failed portal account step leaves the paid matter in place and shows staff "Portal account not made" with Retry.

MOD-ITK-07 The public flow records the lead before payment, refuses a changed amount, rechecks the slot, and stores consent with version, IP and user agent.

MOD-ITK-08 The public flow answers 429 past the rate setting and refuses a tampered step token.

MOD-ITK-09 The seed questionnaire renders for a client, autosaves, works offline and syncs, submits, and stays editable with every edit audited.

MOD-ITK-10 A masked SSN with a leading zero saves, reads back exactly, stays sealed in storage, logs and events, stays masked for clients, and is shown to attorneys, staff and admins, who also get it on the client contact.

MOD-ITK-11 An upload of a renamed EXE is refused by magic bytes; a PDF lands as a core file on the matter.

MOD-ITK-12 Editing a form makes a new version; an answer given on version 1 still shows against version 1.

MOD-ITK-13 A disqualifier rule flags the answer for staff and the client can still submit.

MOD-ITK-14 The conflict check runs on every named person; a hit shows on the staff intake and never on a public page.

MOD-ITK-15 Booking offers only slots the rules and the core calendar allow, in the firm's zone, across a daylight saving change.

MOD-ITK-16 With no payment processor linked, card is hidden and the other methods work.

MOD-ITK-17 Every screen action has an agent endpoint, including phone intake.


---

The shared rules below apply to every batch 2 module.

## 2. Fixed decisions

- **Order.** Batch 1's module API update (CORE-01 to CORE-29) lands first. Then module API update 2 (CORE-30 onward) and the opening invoice import ship as one signed core update. The marketplace listing work builds beside it. Then the nine modules build in parallel. Section 18 has the order.
- **Marketplace modules, not core.** Each module is its own signed package and container image under every rule in core PRD sections 9 and 9.9. The core installs and runs with none of them.
- **One repo per module.** Each module lives in its own repo, CharitonMedia/togavsu-{id}: togavsu-intake, togavsu-discovery, togavsu-phone, togavsu-phone-zoom, togavsu-phone-google, togavsu-workflows, togavsu-google-notebooklm, togavsu-matter-wiki and togavsu-mo-estate-planning. Images publish to ghcr.io/charitonmedia/togavsu-{id}. Each repo copies the layout and CI of the batch 1 module repos.
- **Public kit only.** Every module is built only from the public kit (pkg/modulekit, cmd/togavsu-module, pkg/modulekit/coretest), the public API and the docs, the same way an outside author would build one. This batch tests the module system for future contributors as much as it ships features. A gap a module hits goes into docs/modules/CONTRIBUTOR-GAPS.md and gets fixed in the core, never worked around inside the module.
- **Author and version.** Author Chariton Media for all nine. Each starts at 1.0.0.
- **Price and license.** Eight modules are free under "Same as Togavsu", the core's source-available license. mo-estate-planning is $150 a month per firm under a Chariton Media commercial license, and its repo is private. Chariton Media sells, bills and licenses it outside Togavsu (section 15.5). The listing shows the price as the provider's information, and the author can change it (section 17), because Patrick said the fee is subject to change.
- **Self-contained.** No module reads core tables. Each has its own schema, mod_{id} with hyphens as underscores, links to core records by id with ON DELETE RESTRICT, and copies no core record. Every file is a core file record. Modules reach each other only through core-brokered service contracts (CORE-31), never by calling another module's address.
- **Access comes from the core.** Roles, approved scopes and any restriction the firm's admin sets are decided in the core's service layer for every module call. Every signed-in staff, attorney and admin user reaches every matter; staff have the same access as attorneys, and only admins change settings, users, roles and access. Clients reach only their matters' shared items, inside the access window. A service call runs as the module's service principal.
- **No restarts.** Installing, configuring, updating, disabling and removing a module never restarts the core.
- **Endpoints for agents.** Every action on a module screen is also a JSON endpoint under /m/{id}/api/, authenticated by a context token from POST /api/v1/modules/{id}/context-tokens. Each module serves /m/{id}/api/openapi.json and lists its endpoints in its help guide.
- **Every tunable is a setting.** Any value a firm might change is a module setting, checked by settings.CheckModule. Limits an outside service fixes stay constants.
- **Credentials at runtime only.** Zoom, Google, NotebookLM connector and AI keys are entered by the firm admin, or for the marketplace by its operator, at runtime. Secrets sit in the core's sealed secret store or as secret settings, never in a module table, log or response. The build creates no service credential and never uses client data.
- **Outside services are faked in every test.** No test, CI job or default setting reaches Zoom, Google, NotebookLM, a payment service or an AI provider.
- **AI goes through the core.** Every model call is a createAiCall with a task the manifest declares in ai_tasks. The module never holds a provider key, and the core's router and call log apply.
- **Time.** Every stored time is timestamptz. Provider timestamps pass through as ISO strings. Date-only values stay dates. "Today" is computed in the firm's time zone. Unified's naive-timestamp bug is the reason.
- **Release stays private.** Images and packages stay private, and no listing goes public, until Patrick says so. The build tests against a local marketplace.

## 5. Shared module rules

Every rule in batch 1 PRD section 5 holds: manifest, data, access, events, help and agent endpoints. These change or add:

- **Code.** Go standard library and the kit's dependencies, server-rendered HTMX pages, a Dockerfile that builds on Ubuntu 26.04 and ships a `scratch` image, and serve and package subcommands. mo-estate-planning is the one exception, in section 16.
- **Repos.** Each lane writes only its own repo. A lane that needs a core change files it in CONTRIBUTOR-GAPS.md through the module-core lane; it never edits the core repo.
- **CI.** Each repo runs gofmt, go vet, go test -race against a Postgres 17 service, togavsu-module check -installable -strict package, and a docker build, as the batch 1 repos do. Each also gets a release workflow (section 17.5).
- **Contracts.** A consumer works when no provider is linked and says so on screen, in plain words naming what to install.
- **Client screens.** A module's client pages come through client-portal's client page slots (batch 1). A module with client screens works without client-portal installed, and shows staff "Client portal not installed" where a share would go.
- **Synthetic data.** Every acceptance test uses batch 1's fixture firm: Example Law LLC, attorney Jordan Testwell (bar MO 00001), matter 2026-0001 Sample v. Placeholder, client Avery Sample, opposing party Riley Placeholder, county Testcounty. Discovery fixtures come from the fictitious set in Unified's docs/model-comparison/fixtures. No real client document is ever a fixture.

### 18.3 Tests

Every module has unit tests and one Postgres acceptance suite built on pkg/modulekit/coretest, which builds and signs the package with a generated test key, installs it on the composed core, approves its scopes, and drives every MOD criterion with users of every role and context and agent tokens. Failure paths are part of each criterion. Outside services are fakes and local test servers only, and test helpers refuse any other host.

### 18.4 Review gate

Every PR gets the Codex checkpoint at its exact base and head SHAs; a missing, failed or stale review blocks the merge. Review-bot comments are fixed by the lane, not passed to Patrick. Fix passes: limit passes to fix the same issue to 3, then raise it with Patrick. When automation stops for any reason, the build controller emails Patrick at the stall-alert address naming the issue, the attempts and what's blocking, and work that doesn't depend on it keeps going.


## Card retry behavior notes (2026-11-24)

These implementation notes clarify payment failure paths without changing the approved criteria.

- An `authorize` 4xx from the pinned core, before a provider request and without a processor result, is a failed attempt. Intake stores the core refusal separately from processor receipts, writes no matter or payment, and tells the lead: “The card could not be processed. Please try a fresh card or contact the firm.” A fresh, unused hosted token starts a new intent at the original server fee. Previously used tokens cannot start another charge.
- Transport failures, 5xx responses and 202 pending receipts remain uncertain. Retries recover the same intent and never authorize another token while its outcome is unknown. A recovery 4xx is not an authorization rejection.
- A confirmed current decline survives recovery `not_found`. It remains available for rebooking and a fresh-card retry; it creates no pending-payment alert.
- Staff same-token or tokenless retries of a confirmed decline return that decline before acquiring a new slot hold. Staff authorization rejections release the hold; public rejections retain the existing public hold and its existing expiry, as public declines do.
- Core rejections notify admins once per intent with a durable dedupe claim. Failed notification delivery remains retryable. The Leads list shows the failed card attempt and offers “Mark resolved,” with the same JSON endpoint, staff permissions, frame CSRF and matter visibility rules as approval resolution. Resolution records the staff member and time; it does not claim payment. A fresh intent can be resolved independently.

Postgres regressions: `review_card_reject_pg_test.go` and `acceptance/review_card_reject_pg_test.go`.

## Core 2i integration (owner approved, 2026-11-24)

- **All-day occupancy (MOD-ITK-15).** Core occupancy/busy intervals now include `all_day`. Intake applies the same non-blocking all-day rule to every all-day interval. Timed intervals still block their times, even alongside an all-day marker. Only an all-day event whose title matches `video_day_title` can mark a video-only day: occupancy has no title and Intake neither infers nor requests it. The firm's zone, booking windows, holidays and video-only format restriction still apply.
- **Deactivated attendees (MOD-ITK-15).** An event with no active attendees is occupied, including when its sole attendee is deactivated. Intake combines firm occupancy with active users' busy intervals. Both staff and public booking rechecks refuse occupied slots without exposing event details to the public.
- **Phone handoff.** Intake provides [intake.handoff.v1](contracts/intake.handoff.v1.md) under required `contracts:provide`. An admin links the phone consumer. Signed `start_from_call` requests verify the forwarded viewer context; only admin, attorney and staff viewers may create leads, otherwise the response is `not_allowed`. The received E.164 number and optional contact/matter ids prefill a phone-source lead; no name, email, consent or other caller details are invented. Creation and the permanent call-id mapping commit atomically. A repeated call id returns that lead with `created: false`, including replay of the same request id. Linked records are checked against the current viewer on creation and replay.
- **Lead navigation (MOD-ITK-17).** The handoff returns module `intake`, staff tab `start`, and only its declared `lead` param. That tab serves `/lead?lead=…` and opens the saved lead. The same staff read is `GET /m/intake/api/leads/{id}`, listed in OpenAPI and help. Core 2i resolves linked navigation live and filters undeclared parameters. Navigation does not bypass lead or linked-record access checks.
- **Video bookings.** Staff and public bookings resolve an omitted format from the offered slot, including video-only days. For video only, `attorney_user_id` selects the booked core attorney; the `booking_attorney_user_id` module setting supplies the default when omitted. Other formats ignore supplied and default attorney ids and recheck busy intervals for all active users. Video requires an active attorney before payment or matter creation. Phone-owned calendar creates send exactly `video: {requested: true, provider: null, host_user_id: <booked attorney core id>, provider_meeting_id: null}` for video, and omit `video` for other formats. The phone module adds the provider meeting and the join link in calendar `location`. The direct-provider fallback below preserves links for firms without phone.
- **Retry stability.** Staff default choices are durable before payment. Public leads retain their selected attorney and effective format. Public continuations save the complete original calendar create body, including video, before calling core, so a lost response replays the same request. Rebooking moves the same event. Intake records its last sent video fields, recovers any pending PATCH with its original idempotency key, and changes only fields that still equal intake's last values. Staff host changes, cleared requests and staff-added video survive retries and rebooking. Switching away clears the whole object only while it entirely matches intake's last request; otherwise it clears only unchanged intake-owned fields and preserves other writers' fields. Existing pre-2i continuations replay their original create body before applying any changed booking metadata.

Postgres coverage: `acceptance/core2i_pg_test.go`, `acceptance/handoff_pg_test.go`, `acceptance/video_pg_test.go`, and the retained booking, payment and continuation regressions. The core dependency pin remains 2h until 2i is published; this integration is verified with an uncommitted workspace pointing to local core 2i. The pre-existing calendar abandonment/recovery lifecycle limitation remains documented in CONTRIBUTOR-GAPS.md.

## Review fix pass 1: video link ownership (2026-11-24)

The owner-requested fallback applies because core fix1 denies module principals both installed-module reads (`listModules` and `getModule`, including phone), even with `modules:read`. Intake cannot safely determine whether phone is installed and enabled through these public operations. No module setting or core-table read substitutes for that missing capability.

- If a meetings provider is linked directly to intake through the core broker, intake keeps its existing synchronous `create_meeting_link` path, using `meeting_host_provider_user_id`. This works without phone. The calendar create omits `video` to avoid also requesting phone automation; intake stores the returned join URL in calendar `location`. This direct path also owns the link when phone is installed and has its own provider link.
- Without a provider linked directly to intake, video bookings retain the core video request for phone to handle through its own linked provider. No synchronous meeting request is sent by intake.
- The link owner is persisted before event creation. Direct requests retain their original input and event-based request id across retries; returned URLs and calendar location writes are durable and idempotent. A retry cannot switch link owners or create a second link. Existing phone-owned continuations retain their original request and owner.

Postgres tests cover both booking channels, an absent phone module with an intake-linked provider, phone with only its own provider link, both modules linked, lost create responses, and repeated completion. Providers and phone automation are local signed test fixtures. This fallback is the shipped behavior until a service-readable core capability can distinguish phone availability.
