/**
 * Booking — input validation + the lead-side booking write.
 *
 * Payment-agnostic. The error strings and HTTP status codes below are the
 * contract the intake funnel already exposes and are pinned byte-for-byte by
 * `qc-veterans-baseline.md`; do not reword them without a QC-visible decision.
 *
 * No calendar hold is created here: the chosen time is recorded on the lead
 * only, and the confirmed event is created at conversion. Avoids orphans.
 */

import { updateBookingHold } from "@/lib/leads";
import type { PriorityTier } from "@/lib/booking/slots";

const VALID_FORMATS = ["in_person", "zoom", "telephone"] as const;
export type MeetingFormat = (typeof VALID_FORMATS)[number];

export interface ValidatedBooking {
  ok: true;
  start: Date;
  durationMinutes: number;
  meetingFormat: MeetingFormat;
  priorityTier: PriorityTier;
  zoomOnly: boolean;
}

export interface InvalidBooking {
  ok: false;
  error: string;
  status: number;
}

export type BookingValidation = ValidatedBooking | InvalidBooking;

/**
 * Validate a booking submission. Short-circuits on the first failure, in the
 * same order the funnel has always checked, so the first error a caller sees
 * is unchanged.
 */
export function validateBookingInput(body: Record<string, unknown>): BookingValidation {
  const startTimeStr = typeof body.startTime === "string" ? body.startTime : "";
  const durationMinutes = typeof body.durationMinutes === "number" ? body.durationMinutes : 0;
  const priorityTier: PriorityTier = body.priorityTier === "emergency" ? "emergency" : "standard";
  const rawFormat = typeof body.meetingFormat === "string" ? body.meetingFormat : "";
  const zoomOnly = body.zoomOnly === true;

  if (!startTimeStr) {
    return { ok: false, error: "startTime is required", status: 400 };
  }
  const requestedStart = new Date(startTimeStr);
  if (isNaN(requestedStart.getTime())) {
    return { ok: false, error: "startTime must be a valid ISO 8601 date", status: 400 };
  }
  if (durationMinutes <= 0) {
    return { ok: false, error: "durationMinutes must be positive", status: 400 };
  }

  let meetingFormat: MeetingFormat;
  if (rawFormat && VALID_FORMATS.includes(rawFormat as MeetingFormat)) {
    meetingFormat = rawFormat as MeetingFormat;
  } else if (zoomOnly) {
    meetingFormat = "zoom";
  } else {
    meetingFormat = "in_person";
  }

  if (zoomOnly && meetingFormat === "in_person") {
    return {
      ok: false,
      error: "In-person meetings are not available on this date. Please choose Zoom or Telephone.",
      status: 422,
    };
  }

  return { ok: true, start: requestedStart, durationMinutes, meetingFormat, priorityTier, zoomOnly };
}

/**
 * Record the chosen time on the lead row. The two gcal_hold_* columns are
 * written NULL: there is no tentative event to track between booking and
 * conversion. Returns undefined when no active pre_consultation lead matched.
 */
export async function recordBookingOnLead(
  leadId: string,
  validated: ValidatedBooking,
): Promise<{ id: string; gcal_hold_event_id: string | null; gcal_hold_expires_at: Date | null } | undefined> {
  return updateBookingHold(
    leadId,
    null,
    null,
    validated.start,
    validated.durationMinutes,
    validated.meetingFormat,
    validated.priorityTier,
  );
}
