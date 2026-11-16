import { NextRequest, NextResponse } from "next/server";
import { requireStaffApi } from "@/lib/auth-guard";
import { db } from "@/lib/db";
import { getAvailableSlots } from "@/lib/google-calendar";

export async function GET(req: NextRequest) {
  const gate = await requireStaffApi();
  if ("response" in gate) return gate.response;

  const { searchParams } = new URL(req.url);
  const tierParam = searchParams.get("tier") ?? "standard";
  const tier: "standard" | "emergency" =
    tierParam === "emergency" ? "emergency" : "standard";

  try {
    const slots = await getAvailableSlots(tier);
    return NextResponse.json({ slots });
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return NextResponse.json({ error: message }, { status: 500 });
  }
}
