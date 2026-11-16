/**
 * Booking — availability reads.
 *
 * Payment-agnostic wrapper over the calendar availability engine so any intake
 * path can ask the same question the paid funnel asks. Deliberately thin: the
 * Google HTTP client, the JWT signing, the module-level token cache and the
 * business-hours constants all stay in `@/lib/google-calendar`, which must
 * remain a single module (the token cache is module-level mutable state).
 *
 * NOTE: `getAvailableSlots` is called once for display and again for the
 * pre-write re-check, with no lock in between. Two concurrent bookers can both
 * pass. That race exists in the current system; this extraction preserves it
 * rather than silently changing behavior.
 */

import { getAvailableSlots, type AvailableSlot } from "@/lib/google-calendar";

export type PriorityTier = "standard" | "emergency";

export type { AvailableSlot };

/** Available consultation slots for a tier. Pass-through to the calendar engine. */
export async function listAvailableSlots(
  tier: PriorityTier,
  fromDate?: Date,
): Promise<AvailableSlot[]> {
  return getAvailableSlots(tier, fromDate);
}

/**
 * True when the requested window is fully contained in one currently-available
 * slot. Throws whatever the calendar read throws; callers decide the status
 * code for a read failure vs. an unavailable slot.
 */
export async function assertSlotStillAvailable(
  tier: PriorityTier,
  requestedStart: Date,
  durationMinutes: number,
): Promise<boolean> {
  const slots = await getAvailableSlots(tier);
  const requestedEnd = new Date(requestedStart.getTime() + durationMinutes * 60 * 1000);

  return slots.some((slot) => {
    const slotStart = new Date(slot.startTime).getTime();
    const slotEnd = new Date(slot.endTime).getTime();
    return requestedStart.getTime() >= slotStart && requestedEnd.getTime() <= slotEnd;
  });
}
