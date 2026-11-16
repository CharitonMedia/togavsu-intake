import { NextRequest, NextResponse } from "next/server";
import { rateLimitAsync, getClientIP } from "@/lib/rate-limit";
import { listAvailableSlots } from "@/lib/booking/slots";

/**
 * GET /api/intake/slots?tier=standard|emergency
 *
 * Returns available appointment slots from Google Calendar. Public (no auth),
 * rate-limited to 10/min/IP to prevent calendar scraping (PRD S3.1).
 */
export async function GET(request: NextRequest) {
  const ip = getClientIP(request);
  const rl = await rateLimitAsync(`slots:${ip}`, 10, 60_000);
  if (!rl.allowed) {
    return NextResponse.json(
      { error: "Too many requests. Please try again later." },
      { status: 429, headers: { "Retry-After": String(Math.ceil((rl.resetAt - Date.now()) / 1000)) } },
    );
  }

  const tier = request.nextUrl.searchParams.get("tier");
  if (!tier || (tier !== "standard" && tier !== "emergency")) {
    return NextResponse.json(
      { error: "Query parameter 'tier' is required and must be 'standard' or 'emergency'" },
      { status: 400 },
    );
  }

  try {
    const slots = await listAvailableSlots(tier);
    return NextResponse.json({ slots });
  } catch (err: unknown) {
    console.error("[intake/slots] failed:", err);
    return NextResponse.json(
      { error: "Failed to retrieve available appointment slots" },
      { status: 500 },
    );
  }
}
