import type { AnswerMap, FieldValue } from "../definitions/types";

/**
 * Auto-compute derived field values based on current answers.
 * Called whenever answers change. Returns a map of field ID → computed value.
 */
export function computeDerivedValues(answers: AnswerMap): Record<string, FieldValue> {
  const computed: Record<string, FieldValue> = {};
  const get = (key: string) => {
    const entry = answers[key];
    if (!entry || entry.state !== "answered") return "";
    return String(entry.value ?? "");
  };

  // Trust name: "[Client Name] Revocable Trust"
  const fullName = get("client.full_name");
  if (fullName) {
    computed["trustName"] = `${fullName} Revocable Trust`;
  }

  // Named trustees: auto-set based on marital status
  const maritalStatus = get("client.marital_status");
  const spouseName = get("spouse.full_name");
  if (maritalStatus === "Married" && spouseName) {
    computed["namedTrustees"] = `${fullName} and ${spouseName}`;
  } else if (fullName) {
    computed["namedTrustees"] = fullName;
  }

  // Full name composition (if first + last are set but full_name is not)
  const firstName = get("client.first_name");
  const lastName = get("client.last_name");
  const prefix = get("client.prefix");
  const suffix = get("client.suffix");
  if (firstName && lastName && !get("client.full_name")) {
    const parts = [prefix, firstName, lastName, suffix].filter(Boolean);
    computed["clientFullName"] = parts.join(" ");
  }

  // Spouse full name
  const spouseFirst = get("spouse.first_name");
  const spouseLast = get("spouse.last_name");
  if (spouseFirst && spouseLast && !get("spouse.full_name")) {
    computed["spouseFullName"] = `${spouseFirst} ${spouseLast}`;
  }

  // Default distribution age based on marital status
  if (!answers["options.distribution_age_threshold"]) {
    computed["defaultDistributionAge"] = maritalStatus === "Married" ? "25" : "18";
  }

  // POA agent defaults: spouse as first agent for client, client as first agent for spouse
  if (maritalStatus === "Married" && spouseName && fullName) {
    computed["poaDpaClient"] = [{ _id: "default-1", name: spouseName, address: "" }];
    computed["poaDpaSpouse"] = [{ _id: "default-1", name: fullName, address: "" }];
    computed["poaHealthcareClient"] = [{ _id: "default-1", name: spouseName, address: "" }];
    computed["poaHealthcareSpouse"] = [{ _id: "default-1", name: fullName, address: "" }];
  }

  return computed;
}
