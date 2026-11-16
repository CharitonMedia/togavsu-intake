import { describe, it, expect, beforeAll } from "vitest";
import { createWorkflowToken, verifyWorkflowToken } from "@/lib/workflow-token";

// The portal-to-funnel handoff (2026-09-01). A portal client whose questionnaire
// pick landed in another practice area clicks through to book a paid consult for
// that second problem. The token carries WHO (their authenticated contact id) so
// runPostPayment attaches the new matter to the client they already are, instead
// of inserting a second contact the way it always has (the mechanism behind the
// three duplicate contacts in BUG-015).
//
// The contact id is the thing that must not be forgeable in a browser.
beforeAll(() => {
  process.env.BETTER_AUTH_SECRET ??= "test-secret-for-token-signing";
});

const STEP = "additional_intake";

describe("additional-intake handoff token", () => {
  it("round-trips the contact id and the picked practice area", () => {
    const token = createWorkflowToken({
      leadId: "",
      step: STEP,
      sub: "client@example.com",
      contactId: "11111111-2222-3333-4444-555555555555",
      practiceArea: "family_law",
    });
    const v = verifyWorkflowToken(token, STEP);
    expect(v.valid).toBe(true);
    expect(v.contactId).toBe("11111111-2222-3333-4444-555555555555");
    expect(v.practiceArea).toBe("family_law");
  });

  it("refuses a token whose contact id was edited in the browser", () => {
    const token = createWorkflowToken({
      leadId: "",
      step: STEP,
      sub: "client@example.com",
      contactId: "11111111-2222-3333-4444-555555555555",
    });
    const [payloadB64, sigB64] = token.split(".");
    const payload = JSON.parse(Buffer.from(payloadB64, "base64url").toString());
    payload.contactId = "99999999-9999-9999-9999-999999999999"; // someone else
    const forged =
      Buffer.from(JSON.stringify(payload)).toString("base64url") + "." + sigB64;

    const v = verifyWorkflowToken(forged, STEP);
    expect(v.valid).toBe(false);
    expect(v.contactId).toBeUndefined();
  });

  it("refuses a handoff token presented at another step", () => {
    const token = createWorkflowToken({
      leadId: "",
      step: STEP,
      sub: "client@example.com",
      contactId: "11111111-2222-3333-4444-555555555555",
    });
    expect(verifyWorkflowToken(token, "payment").valid).toBe(false);
    expect(verifyWorkflowToken(token, "booking").valid).toBe(false);
  });

  it("expires", () => {
    const token = createWorkflowToken({
      leadId: "",
      step: STEP,
      sub: "client@example.com",
      contactId: "11111111-2222-3333-4444-555555555555",
      expiresInMs: -1,
    });
    const v = verifyWorkflowToken(token, STEP);
    expect(v.valid).toBe(false);
    expect(v.error).toMatch(/expired/i);
  });

  // Every other token in the funnel predates this field and must be unaffected.
  it("leaves an ordinary funnel token without a contact id", () => {
    const token = createWorkflowToken({
      leadId: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
      step: "booking",
      sub: "prospect@example.com",
    });
    const v = verifyWorkflowToken(token, "booking");
    expect(v.valid).toBe(true);
    expect(v.leadId).toBe("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee");
    expect(v.contactId).toBeUndefined();
  });
});
