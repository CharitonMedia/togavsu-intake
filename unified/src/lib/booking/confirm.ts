/**
 * Booking — confirmed consultation calendar event.
 *
 * Payment-agnostic. Holds were removed from the funnel, so there is no
 * tentative event to promote: the confirmed event is created at conversion,
 * post-commit and best-effort.
 *
 * Writes go through `createCalendarEvent`, which is gated by
 * CALENDAR_WRITES_DISABLED === "true" — that guard is what keeps dev QC from
 * mutating the real firm calendar, so this module must never bypass it by
 * talking to the Google API directly.
 *
 * The identical summary/description construction also lives in
 * `src/app/api/staff-intake/route.ts` with a different description body.
 * Unifying the two would be a behavior change and is deliberately not done.
 */

import { createCalendarEvent, type CalendarEventParams } from "@/lib/google-calendar";

export interface ConfirmedBookingInput {
  matterId: string;
  fullName: string;
  email: string;
  phone: string | null;
  practiceAreaSlug: string;
  scheduledAt: Date;
  durationMinutes: number;
  meetingFormat: string;
  priorityTier: string;
}

/** Build the Google Calendar event params for a confirmed consultation. */
export function buildConsultEventParams(input: ConfirmedBookingInput): CalendarEventParams {
  const formatLabels: Record<string, string> = {
    in_person: "In-Person",
    zoom: "Zoom",
    telephone: "Telephone",
  };
  const formatLabel = formatLabels[input.meetingFormat] ?? input.meetingFormat;
  const startTime = new Date(input.scheduledAt);
  const endTime = new Date(startTime.getTime() + input.durationMinutes * 60 * 1000);
  const location =
    input.meetingFormat === "in_person"
      ? "Nolan Law Firm, 210 N Elson St Ste A, Kirksville MO 63501"
      : input.meetingFormat === "zoom"
        ? "Zoom (link to follow)"
        : "Telephone";

  return {
    summary: `Consultation — ${input.fullName} (${formatLabel})`,
    startTime: startTime.toISOString(),
    endTime: endTime.toISOString(),
    description: `Practice Area: ${input.practiceAreaSlug}\nTier: ${input.priorityTier}\nFormat: ${formatLabel}\nPhone: ${input.phone ?? "N/A"}\nEmail: ${input.email}`,
    location,
    status: "confirmed",
  };
}

/**
 * Create the confirmed consultation event. Non-throwing: returns the event id
 * on success, null on failure (logged). Persisting that id onto the
 * appointments row is the caller's job.
 */
export async function createConfirmedConsultEvent(
  input: ConfirmedBookingInput,
): Promise<{ eventId: string } | null> {
  try {
    const result = await createCalendarEvent(buildConsultEventParams(input));
    return { eventId: result.eventId };
  } catch (err) {
    console.error("[POST-PAYMENT] GCal create error (non-fatal):", err);
    return null;
  }
}
