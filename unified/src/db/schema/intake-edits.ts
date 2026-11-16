import { pgTable, uuid, varchar, text, timestamp } from "drizzle-orm/pg-core";

// FK target resolved when matters.ts FK references are re-enabled.
//
import { matters } from "./matters";

export const intakeEdits = pgTable("intake_edits", {
  id: uuid("id").primaryKey().defaultRandom(),
  matterId: uuid("matter_id")
    .notNull()
    .references(() => matters.id, { onDelete: "cascade" }),
  editedBy: varchar("edited_by", { length: 255 }).notNull(),
  editorRole: varchar("editor_role", { length: 20 }).notNull(),
  editorName: varchar("editor_name", { length: 255 }).notNull(),
  fieldPath: text("field_path").notNull(),
  oldValue: text("old_value"),
  newValue: text("new_value"),
  editType: varchar("edit_type", { length: 20 }).notNull(),
  note: varchar("note", { length: 500 }),
  createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
});
