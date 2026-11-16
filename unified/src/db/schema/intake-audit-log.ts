import {
  pgTable,
  serial,
  uuid,
  text,
  varchar,
  timestamp,
  jsonb,
  index,
} from "drizzle-orm/pg-core";

// FK target resolved when auth.ts and contacts.ts FK references are
// re-enabled.
//
import { user } from "./auth";
import { contacts } from "./contacts";
import { matters } from "./matters";

// PORT NOTE: source intake portal used `client_id` FK to the (now-DROPPED)
// `clients` table. In v3, clients are unified into contacts (Standing
// Decision: "CONTACTS IS ONE TABLE WITH KIND ENUM"). Column renamed to
// contact_id during the 2026-05-26 audit pass. App code referencing
// client_id needs a corresponding rename.

export const intakeAuditLog = pgTable(
  "intake_audit_log",
  {
    id: serial("id").primaryKey(),
    staffUserId: text("staff_user_id")
      .notNull()
      .references(() => user.id),
    contactId: uuid("contact_id")
      .references(() => contacts.id),
    matterId: uuid("matter_id")
      .references(() => matters.id, { onDelete: "set null" }),
    action: text("action").notNull(),
    details: jsonb("details"),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (t) => ({
    // Indexes ported from the deployed intake portal shape, missed in
    // the v3 carry. Restored during the 2026-05-26 audit pass.
    staffIdx: index("idx_intake_audit_staff").on(t.staffUserId),
    timeIdx: index("idx_intake_audit_time").on(t.createdAt),
  }),
);
