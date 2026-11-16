import type { AnswerMap, RepeatingEntry } from "../definitions/types";
import { US_STATES } from "../definitions/types";
// SERVER-ONLY (pg via firm-settings): document dates are firm-zone today (firm_settings.timezone).
import { todayInFirmZone } from "@/lib/format-datetime";

/**
 * Serializes the flat answer map into a structured IntakeData JSON
 * that matches the document assembly engine's expected format.
 *
 * The engine expects:
 * {
 *   trust_family: "revocable-trust",
 *   client: { prefix, first_name, last_name, ... },
 *   spouse: { ... } | null,
 *   children: [{ name, dob, relationship, ... }],
 *   fiduciaries: { successor_trustees: [...], dpa_agents: [...], ... },
 *   trust: { name, date, type, grantor_term },
 *   options: { distribution_method, qtip_trust, ... },
 * }
 */
export function serializeRevocableTrust(answers: AnswerMap, matterType: string): Record<string, unknown> {
  const get = (key: string) => {
    const entry = answers[key];
    if (!entry || entry.state === "skipped") return undefined;
    if (entry.state === "idk") return "__IDK__";
    return entry.value;
  };

  const getRepeating = (key: string): RepeatingEntry[] => {
    const entry = answers[key];
    if (!entry || !Array.isArray(entry.value)) return [];
    // Filter to only objects (RepeatingEntry), not plain strings
    return entry.value.filter((v): v is RepeatingEntry => typeof v === "object" && v !== null);
  };

  const getRepeatingFiduciaries = (key: string) =>
    getRepeating(key)
      .map((e) => ({
        name: (e.name as string) ?? "",
        address: (e.address as string) ?? "",
      }))
      .filter((e) => e.name.trim() !== "");

  const maritalStatus = get("client.marital_status") as string | undefined;

  // Build client. Engine field is `address` (renamed from `street` in Phase B).
  const client: Record<string, unknown> = {
    prefix: get("client.prefix"),
    first_name: get("client.first_name"),
    last_name: get("client.last_name"),
    full_name: get("client.full_name"),
    suffix: get("client.suffix"),
    dob: get("client.dob"),
    ssn: get("client.ssn"),
    gender: get("client.gender"),
    is_us_citizen: get("client.is_us_citizen"),
    email: get("client.email"),
    phone: get("client.phone"),
    address: get("client.address"),
    city: get("client.city"),
    state: get("client.state"),
    zip: get("client.zip"),
    county: get("client.county"),
    marital_status: maritalStatus,
  };

  // Build spouse (if married or widow/widower). Same address-rename applies.
  let spouse: Record<string, unknown> | null = null;
  if (maritalStatus === "Married" || maritalStatus === "Widow/Widower") {
    const sameAddress = get("spouse.same_address") !== false;
    spouse = {
      prefix: get("spouse.prefix"),
      full_name: get("spouse.full_name"),
      first_name: get("spouse.first_name"),
      last_name: get("spouse.last_name"),
      dob: get("spouse.dob"),
      ssn: get("spouse.ssn"),
      gender: get("spouse.gender"),
      email: get("spouse.email"),
      phone: get("spouse.phone"),
      is_us_citizen: get("spouse.is_us_citizen"),
      is_deceased: maritalStatus === "Widow/Widower" ? true : false,
      marital_status: maritalStatus,
      address: sameAddress ? get("client.address") : get("spouse.street"),
      city: sameAddress ? get("client.city") : get("spouse.city"),
      state: sameAddress ? get("client.state") : get("spouse.state"),
      zip: sameAddress ? get("client.zip") : get("spouse.zip"),
      county: sameAddress ? get("client.county") : get("spouse.county"),
    };
  }

  // Build children
  const children = getRepeating("children").map((c) => ({
    name: c.name ?? "",
    dob: c.dob ?? "",
    relationship: c.relationship ?? "child",
    is_deceased: c.is_deceased ?? false,
    date_of_death: c.date_of_death ?? null,
  }));

  // Derive named_trustees from client (and spouse if married)
  const clientFullName = (get("client.full_name") as string) ?? "";
  const spouseFullName = spouse ? (get("spouse.full_name") as string) ?? "" : "";
  const namedTrustees =
    maritalStatus === "Married" && spouseFullName
      ? `${clientFullName} and ${spouseFullName}`
      : clientFullName;

  // Build fiduciaries
  const fiduciaries: Record<string, unknown> = {
    named_trustees: namedTrustees,
    successor_trustees: getRepeatingFiduciaries("fiduciaries.successor_trustees"),
    personal_representatives: getRepeatingFiduciaries("fiduciaries.personal_representatives"),
    guardian_person: get("fiduciaries.guardian_person.name")
      ? { name: get("fiduciaries.guardian_person.name"), address: get("fiduciaries.guardian_person.address") }
      : null,
    guardian_person_successor: get("fiduciaries.guardian_person_successor.name")
      ? { name: get("fiduciaries.guardian_person_successor.name") }
      : null,
    guardian_estate: get("fiduciaries.guardian_estate.name")
      ? { name: get("fiduciaries.guardian_estate.name"), address: get("fiduciaries.guardian_estate.address") }
      : null,
    trust_protector: get("fiduciaries.trust_protector.name")
      ? { name: get("fiduciaries.trust_protector.name"), address: get("fiduciaries.trust_protector.address") }
      : null,
    trust_protector_remover: get("fiduciaries.trust_protector_remover"),
    distribution_trustee: get("fiduciaries.distribution_trustee.name")
      ? { name: get("fiduciaries.distribution_trustee.name"), address: get("fiduciaries.distribution_trustee.address") }
      : null,
  };

  // POA agents based on marital status
  if (maritalStatus === "Married") {
    fiduciaries.dpa_agents_client = getRepeatingFiduciaries("fiduciaries.dpa_agents_client");
    fiduciaries.dpa_agents_spouse = getRepeatingFiduciaries("fiduciaries.dpa_agents_spouse");
    fiduciaries.healthcare_agents_client = getRepeatingFiduciaries("fiduciaries.healthcare_agents_client");
    fiduciaries.healthcare_agents_spouse = getRepeatingFiduciaries("fiduciaries.healthcare_agents_spouse");
  } else {
    fiduciaries.dpa_agents = getRepeatingFiduciaries("fiduciaries.dpa_agents");
    fiduciaries.healthcare_agents = getRepeatingFiduciaries("fiduciaries.healthcare_agents");
  }

  // Build trust. Engine auto-derives `type` ("individual" | "joint") from
  // marital_status if omitted, so we don't set it here. `entity_type` is
  // a portal-only annotation kept for staff review; engine ignores it.
  const trust: Record<string, unknown> = {
    name: get("trust.name"),
    date: get("trust.date"),
    entity_type: "Trust",
    grantor_term: get("trust.grantor_term") ?? "Grantor",
  };

  // Build options. Phase B drops include_slayer_rule (always rendered) and
  // include_homestead (deleted from model). Engine field is
  // trust_protector_married (renamed from trust_protector).
  const options: Record<string, unknown> = {
    distribution_method: get("options.distribution_method"),
    distribution_age_threshold: get("options.distribution_age_threshold"),
    survivorship_days: get("options.survivorship_days") ?? 3,
    tangible_property_beneficiary: get("options.tangible_property_beneficiary"),
    personal_representative_term: get("options.personal_representative_term"),
    memorial_names: get("options.memorial_names"),
    exercise_poa: get("options.exercise_poa"),
    exercise_poa_text: get("options.exercise_poa_text"),
    // RT-DA Document Preferences (added in Phase A)
    dpoa_scope: get("options.dpoa_scope"),
    dpoa_limited_scope_text: get("options.dpoa_limited_scope_text"),
    hipaa_scope: get("options.hipaa_scope"),
    hipaa_excluded_conditions: get("options.hipaa_excluded_conditions"),
    trustees_may_appoint_successors: get("options.trustees_may_appoint_successors"),
    initial_funding_method: get("options.initial_funding_method"),
    // RT-5 DPOA agent mode
    dpa_agent_mode: get("options.dpa_agent_mode"),
    // RT-BD Beneficiary Deeds
    include_beneficiary_deed: get("options.include_beneficiary_deed"),
    include_beneficiary_deed_revocation: get("options.include_beneficiary_deed_revocation"),
  };

  // Married-only options
  if (maritalStatus === "Married") {
    options.marriage_date = get("options.marriage_date");
    options.community_property = get("options.community_property");
    options.qtip_trust = get("options.qtip_trust");
    options.trust_protector_married = get("options.trust_protector_married");
  }

  // Divorced-only options
  if (maritalStatus === "Divorced") {
    options.divorce_decree_affects_estate = get("options.divorce_decree_affects_estate");
    options.divorce_date = get("options.divorce_date");
    options.divorce_county = get("options.divorce_county");
    options.ex_spouse_name = get("options.ex_spouse_name");
    options.qdro_in_place = get("options.qdro_in_place");
    options.decree_beneficiary_restrictions = get("options.decree_beneficiary_restrictions");
    options.decree_restriction_description = get("options.decree_restriction_description");
    options.decree_life_insurance_obligations = get("options.decree_life_insurance_obligations");
  }

  // Widow/Widower-only options
  if (maritalStatus === "Widow/Widower") {
    options.dsue_election = get("options.dsue_election");
    options.qtip_waiver = get("options.qtip_waiver");
    options.exempt_nonexempt_shares = get("options.exempt_nonexempt_shares");
    options.exempt_common_trust_age = get("options.exempt_common_trust_age");
    options.nonexempt_common_trust_age = get("options.nonexempt_common_trust_age");
  }

  // Purchase option
  if (get("options.purchase_option")) {
    options.purchase_option = true;
    options.purchase_option_beneficiary = get("options.purchase_option_beneficiary");
    options.purchase_option_property = get("options.purchase_option_property");
    options.purchase_option_price = get("options.purchase_option_price");
    options.purchase_option_inflation_adjusted = get("options.purchase_option_inflation_adjusted");
    options.purchase_option_cost_payer = get("options.purchase_option_cost_payer");
  }

  // Charitable remainder trust
  if (get("options.charitable_remainder_trust.enabled")) {
    options.charitable_remainder_trust = {
      enabled: true,
      name: get("options.charitable_remainder_trust.name"),
      recipient: get("options.charitable_remainder_trust.recipient"),
      charity: get("options.charitable_remainder_trust.charity"),
      term_years: get("options.charitable_remainder_trust.term_years"),
      purpose: get("options.charitable_remainder_trust.purpose"),
    };
  }

  // Pet trust
  if (get("options.pet_trust.enabled")) {
    options.pet_trust = {
      enabled: true,
      pet_name: get("options.pet_trust.pet_name"),
      pet_type: get("options.pet_trust.pet_type"),
      funding_amount: get("options.pet_trust.funding_amount"),
      trustee: get("options.pet_trust.trustee"),
      trustee_address: get("options.pet_trust.trustee_address"),
      caretaker: get("options.pet_trust.caretaker"),
      caretaker_address: get("options.pet_trust.caretaker_address"),
      enforcer: get("options.pet_trust.enforcer"),
    };
  }

  // Amendment fields
  if (matterType === "revocable-trust-amendment") {
    options.is_amendment = true;
    options.original_trust_name = get("options.original_trust_name");
    options.original_trust_date = get("options.original_trust_date");
    options.original_trustees = get("options.original_trustees");
    options.amendment_number = get("options.amendment_number");
    options.amendment_articles = get("options.amendment_articles");
    options.amendment_text = get("options.amendment_text");
  }

  // Build beneficiaries — Phase B reshape: engine now expects an object
  // { primary: [...], contingent: [...], equal_to_children: bool } instead of
  // a flat list with is_contingent flags. share_percent is a 0-100 number.
  const equalToChildren = get("beneficiaries.equal_to_children") === true;

  const buildBenefList = (key: string): Array<Record<string, unknown>> =>
    getRepeating(key)
      .map((entry) => {
        const raw = entry.share_percent;
        const pct = typeof raw === "number" ? raw : parseFloat(String(raw ?? "0"));
        return {
          name: (entry.name as string) ?? "",
          share_percent: isNaN(pct) ? 0 : pct,
          relationship: (entry.relationship as string) ?? null,
        };
      })
      .filter((b) => b.name.trim() !== "");

  const beneficiaries: Record<string, unknown> = {
    equal_to_children: equalToChildren,
    // When equal_to_children=true the engine synthesises primary[] from
    // children at render time, so leave primary[] empty here.
    primary: equalToChildren ? [] : buildBenefList("beneficiaries.primary"),
    contingent: buildBenefList("beneficiaries.contingent"),
  };

  // Collect IDK fields
  const idkFields: string[] = [];
  for (const [fieldId, entry] of Object.entries(answers)) {
    if (entry.state === "idk") idkFields.push(fieldId);
  }

  // Collect skipped fields
  const skippedFields: string[] = [];
  for (const [fieldId, entry] of Object.entries(answers)) {
    if (entry.state === "skipped") skippedFields.push(fieldId);
  }

  // Build deeds (RT-BD repeating) — pass through portal entries directly so
  // the engine's DeedInfo model picks them up. The engine parses the
  // beneficiaries_text textarea into structured DeedBeneficiaryInfo entries.
  const deeds = getRepeating("deeds").map((d) => ({
    source_mode: (d.source_mode as string) ?? "manual",
    asset_description: d.asset_description ?? null,
    property_county: d.property_county ?? null,
    recording_county: d.recording_county ?? null,
    property_description_mode: (d.property_description_mode as string) ?? "legal_description",
    legal_description: d.legal_description ?? null,
    beneficiaries_text: d.beneficiaries_text ?? null,
  }));

  return {
    trust_family: "revocable-trust",
    matter_type: matterType,
    client,
    spouse,
    children,
    beneficiaries,
    fiduciaries,
    trust,
    options,
    deeds,
    // Engine requires document.date; firm/attorney/notary now load from
    // engine/config/firm.yaml so they're NOT carried in intake JSON.
    document: {
      date: todayInFirmZone(),
    },
    _meta: {
      idk_fields: idkFields,
      skipped_fields: skippedFields,
      serialized_at: new Date().toISOString(),
      engine_version: "1.0",
    },
  };
}

/**
 * Main entry point: serialize answers based on track ID.
 */
export function serializeAnswers(
  trackId: string,
  answers: AnswerMap,
  matterType: string,
): Record<string, unknown> {
  switch (trackId) {
    case "revocable-trust":
      return serializeRevocableTrust(answers, matterType);
    case "irrevocable-trust":
      return serializeIrrevocableTrust(answers);
    case "gun-trust":
      // Handles both "gun-trust" and "gun-trust-amendment" matter types (they
      // share track id "gun-trust"); matterType selects the amendment variant.
      return serializeGunTrust(answers, matterType);
    case "special-needs-trust":
      return serializeSpecialNeedsTrust(answers, matterType);
    case "veterans-trust":
      return serializeVeteransTrust(answers, matterType);
    case "llc":
      // Track "llc" (matter types llc / entity_formation) → engine family
      // "business-llc". Portal slug ≠ engine trust_family (edge case 2).
      return serializeLLC(answers, matterType);
    case "corp":
      return serializeCorp(answers, matterType);
    case "nonprofit":
      return serializeNonprofit(answers, matterType);
    // TODO: guardianship and family-law still fall through to the flat-key dump
    // below — they have NO engine family yet (blocked on the DocForge clause-engine
    // design). Every other engine-supported track now has a real serializer above.
    default:
      // Fallback: flatten answers directly
      return flattenAnswers(answers, matterType);
  }
}

function flattenAnswers(answers: AnswerMap, matterType: string): Record<string, unknown> {
  const result: Record<string, unknown> = { matter_type: matterType };
  for (const [key, entry] of Object.entries(answers)) {
    if (key.startsWith("_")) continue;
    result[key] = entry.state === "idk" ? "__IDK__" : entry.value;
  }
  return result;
}

// ── Irrevocable Trust Serializer ─────────────────────────────────────────────
// Converts the flat AnswerMap into the IrrevocableTrustIntakeData shape
// expected by the DocForge document assembly engine.

export function serializeIrrevocableTrust(answers: AnswerMap): Record<string, unknown> {
  const get = (key: string) => {
    const entry = answers[key];
    if (!entry || entry.state === "skipped") return undefined;
    if (entry.state === "idk") return "__IDK__";
    return entry.value;
  };

  const getBool = (key: string, fallback = false): boolean => {
    const v = get(key);
    if (v === undefined || v === null) return fallback;
    return Boolean(v);
  };

  const getRepeating = (key: string): RepeatingEntry[] => {
    const entry = answers[key];
    if (!entry || !Array.isArray(entry.value)) return [];
    return entry.value.filter((v): v is RepeatingEntry => typeof v === "object" && v !== null);
  };

  // ── client ──────────────────────────────────────────────────────────────
  const client: Record<string, unknown> = {
    prefix: get("client.prefix"),
    first_name: get("client.first_name"),
    last_name: get("client.last_name"),
    full_name: get("client.full_name"),
    suffix: get("client.suffix"),
    dob: get("client.dob"),
    ssn: get("client.ssn"),
    gender: get("client.gender"),
    is_us_citizen: get("client.is_us_citizen"),
    email: get("client.email"),
    phone: get("client.phone"),
    street: get("client.address"),
    city: get("client.city"),
    state: get("client.state") ?? "Missouri",
    zip: get("client.zip"),
    county: get("client.county"),
  };

  // ── grantor_2 (joint trusts — HEET / IDGT) ──────────────────────────────
  const isJoint = getBool("options.is_joint_grantor");
  let grantor_2: Record<string, unknown> | null = null;
  if (isJoint) {
    grantor_2 = {
      prefix: get("spouse.prefix"),
      first_name: get("spouse.first_name"),
      last_name: get("spouse.last_name"),
      full_name: get("spouse.full_name"),
      gender: get("spouse.gender"),
      dob: get("spouse.dob"),
    };
  }

  // ── spouse (referenced in trust even when not co-grantor) ───────────────
  const maritalStatus = get("client.marital_status") as string | undefined;
  let spouse: Record<string, unknown> | null = null;
  if (!isJoint && (maritalStatus === "Married" || maritalStatus === "Widow/Widower")) {
    spouse = {
      full_name: get("spouse.full_name"),
      gender: get("spouse.gender"),
    };
  }

  // ── trust ────────────────────────────────────────────────────────────────
  const trust: Record<string, unknown> = {
    name: get("trust.name"),
    name_short: get("trust.name_short"),
    date: get("trust.date") ?? todayInFirmZone(),
    grantor_term: get("trust.grantor_term") ?? "Settlor",
    situs_state: "Missouri",
    purpose: get("options.trust_purpose_description"),
  };

  // ── fiduciaries ──────────────────────────────────────────────────────────
  const successorRaw = getRepeating("fiduciaries.successor_trustees");
  const successorTrustees = successorRaw
    .map((e) => ({ name: String(e.name ?? ""), address: String(e.address ?? "") }))
    .filter((e) => e.name.trim() !== "");

  const hasTrustProtector = getBool("fiduciaries.has_trust_protector", true);
  const hasDistTrustee = getBool("fiduciaries.has_distribution_trustee");
  const hasInvTrustee = getBool("fiduciaries.has_investment_trustee");
  const hasInvAdviser = getBool("fiduciaries.has_investment_adviser");
  const hasDistAdviser = getBool("fiduciaries.has_distribution_adviser");

  const fiduciaries: Record<string, unknown> = {
    trustee: {
      name: get("fiduciaries.trustee.name"),
      gender: get("fiduciaries.trustee.gender") ?? "he",
      address: get("fiduciaries.trustee.address"),
    },
    successor_trustees: successorTrustees,
    // IRC 672(c) disclosure (P. Nolan ruling 2026-07-26). Carried through so
    // the client's approval is recorded in the matter's intake snapshot, not
    // just in the questionnaire UI. IrrevocableFiduciaries allows extra keys.
    trustee_is_related_party: getBool("fiduciaries.trustee_is_related_party"),
    trustee_672c_client_approved: getBool("fiduciaries.trustee_672c_client_approved"),
    trustee_672c_approved_date: get("fiduciaries.trustee_672c_approved_date"),
    distribution_trustee: hasDistTrustee
      ? { name: get("fiduciaries.distribution_trustee.name") }
      : null,
    investment_trustee: hasInvTrustee
      ? { name: get("fiduciaries.investment_trustee.name") }
      : null,
    trust_protector: hasTrustProtector
      ? {
          name: get("fiduciaries.trust_protector.name"),
          address: get("fiduciaries.trust_protector.address"),
        }
      : null,
    trust_protector_vacancy_filler: get("fiduciaries.trust_protector_vacancy_filler"),
    investment_adviser: hasInvAdviser
      ? { name: get("fiduciaries.investment_adviser.name") }
      : null,
    distribution_adviser: hasDistAdviser
      ? { name: get("fiduciaries.distribution_adviser.name") }
      : null,
  };

  // ── beneficiaries ────────────────────────────────────────────────────────
  const beneficiaryRaw = getRepeating("beneficiaries");
  const beneficiaries = beneficiaryRaw
    .map((e) => ({
      name: String(e.name ?? ""),
      relationship: String(e.relationship ?? ""),
      dob: e.dob ?? null,
      share: Number(e.share ?? 0),
      is_minor: Boolean(e.is_minor ?? false),
    }))
    .filter((b) => b.name.trim() !== "");

  // ── options ──────────────────────────────────────────────────────────────
  const variant = (get("options.trust_type_variant") as string) ?? "base-irrevocable";
  const isIlit = variant === "ilit-single-life" || variant === "ilit-second-to-die";
  const isHeet = variant === "heet";
  const isIdgt = variant === "idgt";

  const options: Record<string, unknown> = {
    trust_type_variant: variant,
    is_joint_grantor: isJoint,
    is_grantor_trust: getBool("options.is_grantor_trust"),
    has_solvency_affidavit: true, // always true — Missouri best practice
    has_trust_advisor: isHeet || variant === "trust-protector" || variant === "ilit-second-to-die",
    has_withdrawal_rights: getBool("options.has_withdrawal_rights", isIlit || isHeet || isIdgt),
    has_reservation_of_powers: getBool("options.has_reservation_of_powers", isIdgt || variant === "ilit-single-life"),
    has_family_trust: getBool("options.has_family_trust"),
    has_education_support_trust: isIdgt,
    has_gst_provisions: getBool("options.has_gst_provisions"),
    has_special_needs_trust: getBool("options.has_special_needs_trust"),
    has_grantor_trust_reimbursement: getBool("options.has_grantor_trust_reimbursement"),
    insurance_policy_type: isIlit
      ? (get("options.insurance_policy_type") ?? (variant === "ilit-second-to-die" ? "second-to-die" : "single-life"))
      : "none",
    trust_protector_has_indemnification: false,
    minor_distribution_age: Number(get("options.minor_distribution_age") ?? 21),
    distribution_method: get("options.distribution_method") ?? "discretionary",
    crummey_open_days: get("options.crummey_open_days") ?? "thirty (30)",
    crummey_year_end: getBool("options.crummey_year_end", true),
    spousal_reference: maritalStatus === "Married"
      ? (get("client.gender") === "Female" ? "husband" : "wife")
      : undefined,
    // Extra portal-only fields captured for attorney reference
    trust_purpose_description: get("options.trust_purpose_description"),
    distribution_stages: get("options.distribution_stages"),
    special_distribution_instructions: get("options.special_distribution_instructions"),
    residuary_beneficiaries_note: get("options.residuary_beneficiaries_note"),
    permissible_appointees: get("options.permissible_appointees"),
    grantor_trust_spigot_limitation: get("options.grantor_trust_spigot_limitation"),
    charitable_giving: getBool("options.charitable_giving"),
    charitable_beneficiary_description: get("options.charitable_beneficiary_description"),
    business_interest_transfer: getBool("options.business_interest_transfer"),
    business_interest_description: get("options.business_interest_description"),
    additional_instructions: get("options.additional_instructions"),
    initial_funding: get("options.initial_funding") ?? "Ten Dollars Cash",
    // ILIT-specific
    insurance_carrier: get("options.insurance_carrier"),
    insurance_policy_number: get("options.insurance_policy_number"),
    insurance_face_value: get("options.insurance_face_value"),
    insured_name: get("options.insured_name"),
    insurance_agent_name: get("options.insurance_agent_name"),
    insurance_agent_phone: get("options.insurance_agent_phone"),
    special_needs_beneficiary_name: get("options.special_needs_beneficiary_name"),
  };

  // ── solvency (attorney reference) ────────────────────────────────────────
  const solvency: Record<string, unknown> = {
    no_pending_claims: getBool("solvency.no_pending_claims"),
    pending_claims_description: get("solvency.pending_claims_description"),
    will_remain_solvent: getBool("solvency.will_remain_solvent", true),
  };

  // ── assets (attorney reference) ──────────────────────────────────────────
  const assets: Record<string, unknown> = {
    to_transfer: get("assets.to_transfer"),
    estimated_value: get("assets.estimated_value"),
  };

  return {
    trust_family: "irrevocable-trust",
    client,
    grantor_2,
    spouse,
    children: [],  // irrevocable trust children not separately collected — referenced via beneficiaries
    beneficiaries,
    fiduciaries,
    trust,
    options,
    solvency,
    assets,
    firm: {
      name: "Nolan Law Firm LLC",
      street: "210 N Elson St., Ste. A",
      city: "Kirksville",
      state: "Missouri",
      zip: "63501",
      phone: "(660) 956-4502",
      fax: "(660) 956-4145",
      website: "nemolegal.com",
    },
    document: {
      date: todayInFirmZone(),
    },
  };
}

// ── Gun Trust Serializer ─────────────────────────────────────────────────────
// Converts the flat AnswerMap into the GunTrustIntakeData shape expected by the
// DocForge engine (engine/models.py: GunTrustIntakeData). The engine samples
// (engine/samples/gun-trust-{bronze,silver,gold}.json) are the contract; the
// field map is documented in build-log-gun-trust-serializer.md.
//
// Two things differ from the revocable serializer and are load-bearing:
//   1. The engine field is `client.street` (not `address`), and GunTrustPersonInfo
//      does NOT auto-expand USPS state codes — so state is normalized here.
//   2. GunTrustIntakeData REQUIRES `firm` + `document` inline (revocable loads
//      firm from engine/config/firm.yaml; gun-trust does not — verified against
//      engine/models.py:load_intake_dict). Values below mirror firm.yaml.

export function serializeGunTrust(answers: AnswerMap, matterType: string): Record<string, unknown> {
  const get = (key: string) => {
    const entry = answers[key];
    if (!entry || entry.state === "skipped") return undefined;
    if (entry.state === "idk") return "__IDK__";
    return entry.value;
  };

  const getRepeating = (key: string): RepeatingEntry[] => {
    const entry = answers[key];
    if (!entry || !Array.isArray(entry.value)) return [];
    return entry.value.filter((v): v is RepeatingEntry => typeof v === "object" && v !== null);
  };

  const getRepeatingFiduciaries = (key: string) =>
    getRepeating(key)
      .map((e) => ({
        name: (e.name as string) ?? "",
        address: (e.address as string) ?? "",
      }))
      .filter((e) => e.name.trim() !== "");

  // Expand 2-letter USPS code → full state name. The gun-trust engine models
  // (unlike revocable PersonInfo) have no normalize_state_code validator, and
  // templates compare against full names like "Missouri". US_STATES maps
  // value(code) → label(full name); pass anything else through unchanged.
  const normalizeState = (v: unknown): unknown => {
    if (typeof v !== "string") return v;
    const match = US_STATES.find((s) => s.value === v);
    return match ? match.label : v;
  };

  const today = todayInFirmZone();

  const edition = (get("options.gun_trust_edition") as string) ?? "bronze";
  const isGold = edition === "gold";
  const isSilverOrGold = edition === "silver" || edition === "gold";

  const maritalStatus = get("client.marital_status") as string | undefined;
  const clientGender = get("client.gender") as string | undefined;
  const grantorTerm = (get("trust.grantor_term") as string) ?? (isSilverOrGold ? "Settlor" : "Grantor");
  const stateOfAdministration = normalizeState(get("trust.state"));

  // ── client (engine field is `street`, and state is normalized) ─────────────
  const client: Record<string, unknown> = {
    prefix: get("client.prefix"),
    first_name: get("client.first_name"),
    last_name: get("client.last_name"),
    full_name: get("client.full_name"),
    suffix: get("client.suffix"),
    dob: get("client.dob"),
    ssn: get("client.ssn"),
    gender: clientGender,
    is_us_citizen: get("client.is_us_citizen"),
    email: get("client.email"),
    phone: get("client.phone"),
    street: get("client.address"),
    city: get("client.city"),
    state: normalizeState(get("client.state")),
    zip: get("client.zip"),
    county: get("client.county"),
    marital_status: maritalStatus,
    also_known_as: get("client.also_known_as"),
  };

  // ── spouse (engine wants {full_name, gender, reference}) ───────────────────
  // Only collected when Married (shared-3 is conditional on marital_status).
  let spouse: Record<string, unknown> | null = null;
  if (maritalStatus === "Married") {
    const reference =
      clientGender === "Female" ? "Husband" : clientGender === "Male" ? "Wife" : "Spouse";
    spouse = {
      full_name: get("spouse.full_name"),
      gender: get("spouse.gender"),
      reference,
    };
  }

  // ── beneficiaries (GT-4) ───────────────────────────────────────────────────
  const beneficiaries = getRepeating("beneficiaries")
    .map((b) => {
      const name = (b.name as string) ?? "";
      const raw = b.share_percentage;
      const share = typeof raw === "number" ? raw : parseFloat(String(raw ?? "0"));
      return {
        name,
        full_name: name,
        share: isNaN(share) ? 0 : share,
        relationship: (b.relationship as string) ?? null,
        gender: (b.gender as string) ?? null,
        type: "family",
      };
    })
    .filter((b) => b.name.trim() !== "");

  // ── children (derived) ─────────────────────────────────────────────────────
  // The gun-trust track collects no separate children list; the engine's
  // GunTrustChildInfo (full_name/date_of_birth/relationship) is derived from
  // child beneficiaries. DOB is a known gap (not collected here) → null.
  const children = beneficiaries
    .filter((b) => b.relationship === "child")
    .map((b) => ({
      full_name: b.full_name,
      date_of_birth: null,
      relationship: "child",
    }));

  const hasDescendants = beneficiaries.some(
    (b) => b.relationship === "child" || b.relationship === "grandchild",
  );

  // ── fiduciaries ────────────────────────────────────────────────────────────
  // Bronze auto-names the grantor (+ spouse when Joint) as initial trustee, so
  // fall back to that when the repeating field is empty.
  let initialTrustees = getRepeatingFiduciaries("fiduciaries.initial_trustees");
  if (initialTrustees.length === 0) {
    const clientName = (get("client.full_name") as string) ?? "";
    const spouseName = spouse ? ((get("spouse.full_name") as string) ?? "") : "";
    const isJoint = (get("options.individual_or_joint") as string) === "Joint";
    initialTrustees = [
      ...(clientName ? [{ name: clientName, address: "" }] : []),
      ...(isJoint && spouseName ? [{ name: spouseName, address: "" }] : []),
    ];
  }

  const fiduciaries: Record<string, unknown> = {
    initial_trustees: initialTrustees,
    successor_trustees: getRepeatingFiduciaries("fiduciaries.successor_trustees"),
  };

  // Gold-only trust protector (a Responsible Person under ATF Rule 41F).
  if (get("fiduciaries.trust_protector.name")) {
    fiduciaries.trust_protector = {
      name: get("fiduciaries.trust_protector.name"),
      address: get("fiduciaries.trust_protector.address"),
    };
  }

  // Portal-only fiduciary data — no home on GunTrustFiduciaries (engine ignores
  // unknown keys); retained in the serialized JSON for staff design-sheet review.
  const responsiblePersons = getRepeating("fiduciaries.responsible_persons");
  if (responsiblePersons.length > 0) fiduciaries.responsible_persons = responsiblePersons;
  const dpaAgents = getRepeatingFiduciaries("fiduciaries.dpa_agents");
  if (dpaAgents.length > 0) fiduciaries.dpa_agents = dpaAgents;
  const healthcareAgents = getRepeatingFiduciaries("fiduciaries.healthcare_agents");
  if (healthcareAgents.length > 0) fiduciaries.healthcare_agents = healthcareAgents;
  const otherFamily = getRepeating("fiduciaries.other_family_members");
  if (otherFamily.length > 0) fiduciaries.other_family_members = otherFamily;

  // ── trust (engine GunTrustInfo) ────────────────────────────────────────────
  const trust: Record<string, unknown> = {
    name: get("trust.name"),
    // Engine requires a date string; default to the document date when the
    // client leaves it blank (firm sets the real signing date at execution).
    date: (get("trust.date") as string) ?? today,
    state: normalizeState(get("trust.state")),
    edition,
    grantor_term: grantorTerm,
    individual_or_joint: isSilverOrGold ? get("options.individual_or_joint") : "Individual",
    restatement: get("options.restatement") === true,
  };

  // Schedule A NFA items (GT-5). The current GunTrustInfo model has no
  // `nfa_items` field, so the engine drops them and Schedule A renders empty
  // (engine-side gap, out of scope). Retained here for staff design-sheet review.
  const nfaItems = getRepeating("trust.nfa_items");
  if (nfaItems.length > 0) trust.nfa_items = nfaItems;

  // ── options (GunTrustOptions, extra="allow") ───────────────────────────────
  const options: Record<string, unknown> = {
    gun_trust_edition: edition,
    // Firm-standard drafting constants (identical across all three samples):
    include_state_law_validity: true,
    insert_custom_state_requirements: false,
    attestation_clause: true,
    include_state_law_definitions: true,
    include_state_law_possession: false,
    layout_trust_name_footer: true,
    layout_firm_info_footer: true,
    // Derived / questionnaire-collected:
    state_of_administration: stateOfAdministration,
    restatement: get("options.restatement") === true,
    has_descendants: hasDescendants,
    afterborn_adopted: get("options.afterborn_adopted") === true,
    distribution_method: get("options.distribution_method") ?? "per stirpes",
    contest_provision: get("options.contest_provision") ?? "Standard",
    refer_to_grantor_as: grantorTerm,
    refer_to_incapacity_as: get("options.refer_to_incapacity_as") ?? "guardianship",
    // Portal-only extras (kept for staff; engine allows extra keys on options):
    distribution_age_threshold: get("options.distribution_age_threshold"),
    ancillary_documents: get("options.ancillary_documents"),
    special_provisions_notes: get("options.special_provisions_notes"),
    has_nfa_items: get("options.has_nfa_items") === true,
    has_additional_responsible_persons: get("options.has_additional_responsible_persons") === true,
    has_additional_family_members: get("options.has_additional_family_members") === true,
    additional_family_members: get("options.additional_family_members"),
  };

  // Silver + Gold
  if (isSilverOrGold) {
    options.individual_or_joint = get("options.individual_or_joint");
    options.transfer_ammunition = get("options.ammunition_transfer") === true;
    options.ammunition_type = get("options.ammunition_type");
    options.include_magic_wand = false;
    options.trust_continues_surviving_spouse = get("options.trust_continues_surviving_spouse") !== false;
    options.trustees_compensated = get("options.trustees_compensated") !== false;
    options.decanting_power = get("options.decanting_power") !== false;
    options.survivorship_period_days = get("options.survivorship_period_days") ?? 30;
    options.trustees_may_appoint_successors = get("options.trustees_may_appoint_successors") !== false;
    options.refer_to_personal_rep_as = get("options.refer_to_personal_rep_as") ?? "Personal Representative";
    options.principal_and_income_act = "";
    options.fiduciary_powers_act = "";
    options.rule_against_perpetual_trusts = "Longest period without violating applicable rule";
    options.include_utc_definitions = true;
    options.include_anti_lapse_statutes = true;
  }

  // Gold-only
  if (isGold) {
    options.multiple_state_administration = get("options.multiple_state_administration") === true;
    options.include_trust_protector = get("options.include_trust_protector") === true;
    options.gst_trust_division_power = get("options.gst_trust_division_power") !== false;
    options.remote_distribution =
      get("options.remote_distribution") ??
      "according to the terms of my Dispositive Documents, and if none by intestacy";
    options.list_specific_powers = true;
    options.distribute_personal_property_by = "written memorandum";
    options.residuary_property_distribution = "goes to individuals only";
    options.life_insurance_provisions = true;
    options.payment_legal_obligations = true;
    options.trustee_honor_pledges_gifts = true;
  }

  // Married-only
  if (maritalStatus === "Married") {
    options.marriage_date = get("options.marriage_date");
  }

  // Amendment (matter_type = "gun-trust-amendment")
  if (matterType === "gun-trust-amendment") {
    options.is_amendment = true;
    options.original_trust_name = get("options.original_trust_name");
    options.original_trust_date = get("options.original_trust_date");
    options.original_trustees = get("options.original_trustees");
    options.amendment_number = get("options.amendment_number");
    options.amendment_text = get("options.amendment_text");
  }

  // ── _meta (idk / skipped tracking; mirrors revocable) ──────────────────────
  const idkFields: string[] = [];
  const skippedFields: string[] = [];
  for (const [fieldId, entry] of Object.entries(answers)) {
    if (entry.state === "idk") idkFields.push(fieldId);
    if (entry.state === "skipped") skippedFields.push(fieldId);
  }

  return {
    trust_family: "gun-trust",
    matter_type: matterType,
    client,
    spouse,
    children,
    beneficiaries,
    fiduciaries,
    trust,
    options,
    // GunTrustIntakeData REQUIRES firm + document inline (unlike revocable).
    // Values mirror engine/config/firm.yaml — see build-log-gun-trust-serializer.md.
    firm: {
      name: "Nolan Law Firm, LLC",
      address: "210 N Elson St., Ste A",
      city: "Kirksville",
      state: "Missouri",
      zip: "63501",
      phone: "660.956.4502",
      fax: null,
      website: "https://nemolegal.com",
    },
    attorney: { full_name: "Patrick Nolan" },
    notary: { name: "Erin Nolan", commission_expiration: "2028-09-14" },
    document: {
      date: today,
    },
    _meta: {
      idk_fields: idkFields,
      skipped_fields: skippedFields,
      serialized_at: new Date().toISOString(),
      engine_version: "1.0",
    },
  };
}

// The inline firm block required on the SNT / Veterans (and business) engine
// models. Values mirror engine/config/firm.yaml exactly as serializeGunTrust does
// (serializer.ts firm block above); the engine samples render a slightly
// different firm string, but the gun-trust pass deliberately standardized on the
// firm.yaml values and accepted the cosmetic diff. See
// recon-report-family-serializers.md → FIRM BLOCK.
const FIRM_BLOCK = {
  name: "Nolan Law Firm, LLC",
  address: "210 N Elson St., Ste A",
  city: "Kirksville",
  state: "Missouri",
  zip: "63501",
  phone: "660.956.4502",
  fax: null as string | null,
  website: "https://nemolegal.com",
} as const;

// ── Special Needs Trust Serializer ───────────────────────────────────────────
// Converts the flat AnswerMap into the SNTIntakeData shape (engine/models.py:932).
// Contract: engine/samples/snt-{third-party,self-settled-d4a,self-settled-msa}.json.
// Field map + every divergence: recon-report-family-serializers.md.
//
// Load-bearing differences from gun-trust:
//   1. options.snt_variant is a REQUIRED Literal whose vocabulary does NOT match
//      the portal SNT-1 select; we translate portal→engine here (recon #1).
//   2. SNTIntakeData REQUIRES a singular `beneficiary` (the person with special
//      needs) alongside the beneficiaries[] remainder list (recon #2).
//   3. The fiduciary key is `trustees[]` (a list); the portal collects a single
//      initial_trustee object which we wrap into a one-element list (recon #5).
//   4. `attorney` is REQUIRED (stricter than gun-trust) — always emitted.

// Portal SNT-1 select value → engine SNTOptions.snt_variant Literal (recon #1).
const SNT_VARIANT_MAP: Record<string, string> = {
  "third-party": "third-party",
  supplemental: "third-party",
  "first-party": "self-settled-d4a",
  d4a: "self-settled-d4a",
  pooled: "self-settled-d4a",
  d4c: "self-settled-d4a",
};
// The literals SNTOptions accepts directly — hand-set/engine values pass through
// unchanged so an attorney can override the portal choice (recon #1).
const ENGINE_SNT_VARIANTS = new Set([
  "third-party",
  "self-settled-d4a",
  "self-settled-msa",
  "parental-protection",
  "secure-supplemental",
  "sole-benefit",
]);
// Portal values that signal a self-settled (first-party) trust. Drives Medicaid
// payback / established_by / notice duty — distinct from the engine Literal above
// (recon #1: SNT-9 keys off this set, not off the translated variant).
const SNT_SELF_SETTLED_PORTAL = new Set(["first-party", "d4a", "d4c", "pooled"]);
// Portal values that map to self-settled-d4a but have NO dedicated engine
// template — flagged for attorney review (recon #1).
const SNT_NO_TEMPLATE_PORTAL = new Set(["pooled", "d4c"]);

const SNT_DISBURSEMENT_STANDARD: Record<string, string> = {
  supplemental_only: "Supplemental only",
  health_education_maintenance: "Health, Education, Maintenance and Support",
  sole_benefit: "Sole benefit of beneficiary",
  discretionary_full: "Full discretion",
};
const SNT_REMAINDER_METHOD: Record<string, string> = {
  per_stirpes: "per stirpes",
  surviving_only: "surviving beneficiaries only",
  attorney_drafts: "per attorney drafting",
};

export function serializeSpecialNeedsTrust(
  answers: AnswerMap,
  matterType: string,
): Record<string, unknown> {
  const get = (key: string) => {
    const entry = answers[key];
    if (!entry || entry.state === "skipped") return undefined;
    if (entry.state === "idk") return "__IDK__";
    return entry.value;
  };

  const getRepeating = (key: string): RepeatingEntry[] => {
    const entry = answers[key];
    if (!entry || !Array.isArray(entry.value)) return [];
    return entry.value.filter((v): v is RepeatingEntry => typeof v === "object" && v !== null);
  };

  const getRepeatingFiduciaries = (key: string) =>
    getRepeating(key)
      .map((e) => ({
        name: (e.name as string) ?? "",
        address: (e.address as string) ?? "",
      }))
      .filter((e) => e.name.trim() !== "");

  // SNTPersonInfo etc. have no state-code validator (unlike FirmInfo/PersonInfo);
  // normalize serializer-side as gun-trust does (recon #11).
  const normalizeState = (v: unknown): unknown => {
    if (typeof v !== "string") return v;
    const match = US_STATES.find((s) => s.value === v);
    return match ? match.label : v;
  };

  const today = todayInFirmZone();

  // ── Variant translation + self-settled signal (recon #1, #3) ────────────────
  const rawVariant = get("options.snt_variant") as string | undefined;
  let sntVariant: string;
  if (rawVariant && ENGINE_SNT_VARIANTS.has(rawVariant)) {
    sntVariant = rawVariant; // hand-set engine value passes through
  } else if (rawVariant && SNT_VARIANT_MAP[rawVariant]) {
    sntVariant = SNT_VARIANT_MAP[rawVariant]; // translate portal value
  } else {
    sntVariant = "third-party"; // safe default (also covers idk/undefined)
  }

  const grantorRel = get("grantor.primary.relationship_to_beneficiary") as string | undefined;
  // Self-settled if the portal value is in the first-party set, OR the resolved
  // engine variant is a self-settled literal (hand-set case), OR the grantor is
  // the beneficiary. Do NOT derive this from the engine Literal alone (recon #1).
  const isSelfSettled =
    (rawVariant !== undefined && SNT_SELF_SETTLED_PORTAL.has(rawVariant)) ||
    sntVariant.startsWith("self-settled") ||
    grantorRel === "self";
  const isMsa = sntVariant === "self-settled-msa";
  const establishedBy = isSelfSettled ? "Beneficiary" : "Settlor";

  // Portal variants with no dedicated engine template → attorney review (recon #1).
  const attorneyReview: string[] = [];
  if (rawVariant && SNT_NO_TEMPLATE_PORTAL.has(rawVariant)) {
    attorneyReview.push(
      `snt_variant '${rawVariant}' has no engine template; mapped to self-settled-d4a — attorney review required`,
    );
  }

  // ── client (SNTPersonInfo — from shared client.*; address→street; state norm) ─
  const client: Record<string, unknown> = {
    prefix: get("client.prefix"),
    first_name: get("client.first_name"),
    last_name: get("client.last_name"),
    full_name: get("client.full_name"),
    suffix: get("client.suffix"),
    dob: get("client.dob"),
    ssn: get("client.ssn"),
    gender: get("client.gender"),
    is_us_citizen: get("client.is_us_citizen"),
    email: get("client.email"),
    phone: get("client.phone"),
    street: get("client.address"),
    city: get("client.city"),
    state: normalizeState(get("client.state")),
    zip: get("client.zip"),
    county: get("client.county"),
  };

  // ── beneficiary (SNTBeneficiaryInfo — REQUIRED singular, recon #2) ───────────
  // The person with special needs (SNT-2). Portal-only extras (address, disability
  // type, benefit flags) are retained on the object; the engine ignores them.
  const benName = get("beneficiary.full_name");
  const beneficiary: Record<string, unknown> = {
    name: benName,
    full_name: benName,
    dob: get("beneficiary.dob"),
    ssn: get("beneficiary.ssn"),
    disability_description: get("beneficiary.disability_description"),
    preferred_living_situation: get("options.residential_preferences"),
    address: get("beneficiary.address"),
    disability_type: get("beneficiary.disability_type"),
    receives_ssi: get("beneficiary.receives_ssi"),
    receives_ssdi: get("beneficiary.receives_ssdi"),
    government_benefits_list: get("beneficiary.government_benefits_list"),
  };

  // ── remainder beneficiaries[] (BeneficiaryInfo; share→share_percent, recon #10) ─
  const beneficiaries = getRepeating("remainder_beneficiaries")
    .map((e) => {
      const name = (e.name as string) ?? "";
      const raw = e.share;
      const pct = typeof raw === "number" ? raw : parseFloat(String(raw ?? "0"));
      return {
        name,
        share_percent: isNaN(pct) ? 0 : pct,
        relationship: (e.relationship as string) ?? null,
        // portal-only per-entry extras retained for staff review
        is_charity: e.is_charity,
        ein: e.ein,
      };
    })
    .filter((b) => b.name.trim() !== "");

  // ── fiduciaries (SNTFiduciaries; single initial_trustee → trustees[] wrap #5) ─
  const initialTrusteeName = get("fiduciaries.initial_trustee.name") as string | undefined;
  const trustees =
    initialTrusteeName && initialTrusteeName.trim() !== ""
      ? [{ name: initialTrusteeName, address: (get("fiduciaries.initial_trustee.address") as string) ?? "" }]
      : [];

  const fiduciaries: Record<string, unknown> = {
    trustees,
    successor_trustees: getRepeatingFiduciaries("fiduciaries.successor_trustees"),
  };
  if (get("options.trust_protector.enabled") === true && get("options.trust_protector.name")) {
    fiduciaries.trust_protector = {
      name: get("options.trust_protector.name"),
      address: get("options.trust_protector.address"),
    };
  }
  // Portal-only fiduciary data — no home on SNTFiduciaries; retained (extra=allow).
  if (get("fiduciaries.corporate_trustee.enabled") === true) {
    fiduciaries.corporate_trustee = {
      name: get("fiduciaries.corporate_trustee.name"),
      role: get("fiduciaries.corporate_trustee.role"),
    };
  }

  // ── trust (SNTTrustInfo) ─────────────────────────────────────────────────────
  // grantor_term follows the samples: third-party → "Settlor", self-settled →
  // "Grantor". planning_state present only for third-party (recon variant table).
  const trust: Record<string, unknown> = {
    name: get("trust.name"),
    date: (get("trust.date") as string) ?? today,
    grantor_term: (get("trust.grantor_term") as string) ?? (isSelfSettled ? "Grantor" : "Settlor"),
    trust_voice: "1st Person",
    situs_state: "Missouri",
  };
  if (!isSelfSettled) trust.planning_state = "Missouri";

  // ── options (SNTOptions; snt_variant translated; self-settled derivations) ────
  const disbStd = get("disbursement.supplemental_standard") as string | undefined;
  const remMethod = get("options.remainder_per_stirpes") as string | undefined;

  const options: Record<string, unknown> = {
    snt_variant: sntVariant,
    snt_family: "special-needs-trust",
    is_self_settled: isSelfSettled,
    is_msa_variant: isMsa,
    established_by: establishedBy,
    distribution_standard: (disbStd && SNT_DISBURSEMENT_STANDARD[disbStd]) || "Supplemental only",
    distribution_method: (remMethod && SNT_REMAINDER_METHOD[remMethod]) || "per stirpes",
  };
  if (isSelfSettled) {
    options.state_reimbursement_option = "State first, then all expenses and taxes";
    options.medicaid_payback_required = true;
    // Respect the portal toggle when present; defaults true for self-settled.
    options.duty_to_notify_state = get("options.medicaid_payback.notify_states_on_death") !== false;
  }
  // Portal-only option extras (SNTOptions extra="allow") retained for staff review.
  const medicaidStates = getRepeating("options.medicaid_payback.states");
  if (medicaidStates.length > 0) options.medicaid_payback_states = medicaidStates;
  options.medicaid_payback_formula = get("options.medicaid_payback.formula");
  options.trust_protector_powers = get("options.trust_protector.powers");
  options.letter_of_intent = get("options.letter_of_intent");
  options.care_preferences = get("options.care_preferences");
  options.special_instructions = get("options.special_instructions");
  options.remainder_estate_fallback = get("options.remainder_estate_fallback");
  options.remainder_fallback_charity = get("options.remainder_fallback_charity");

  // ── portal-only top-level blocks (engine ignores unknown keys; staff review) ──
  const grantor = {
    primary: {
      name: get("grantor.primary.name"),
      relationship_to_beneficiary: grantorRel,
      address: get("grantor.primary.address"),
    },
    has_co_grantor: get("grantor.has_co_grantor"),
    co_grantor:
      get("grantor.has_co_grantor") === true
        ? {
            name: get("grantor.co_grantor.name"),
            relationship_to_beneficiary: get("grantor.co_grantor.relationship_to_beneficiary"),
            address: get("grantor.co_grantor.address"),
          }
        : undefined,
    court_case_number: get("grantor.court_case_number"),
    court_jurisdiction: get("grantor.court_jurisdiction"),
  };
  const funding = {
    source: get("funding.source"),
    initial_amount: get("funding.initial_amount"),
    ongoing: get("funding.ongoing"),
    ongoing_description: get("funding.ongoing_description"),
    pour_over_will: get("funding.pour_over_will"),
  };
  const disbursement = {
    supplemental_standard: disbStd,
    housing: get("disbursement.housing"),
    transportation: get("disbursement.transportation"),
    education: get("disbursement.education"),
    recreation: get("disbursement.recreation"),
    medical_supplemental: get("disbursement.medical_supplemental"),
    personal_care: get("disbursement.personal_care"),
    technology: get("disbursement.technology"),
    professional_services: get("disbursement.professional_services"),
    additional_categories: get("disbursement.additional_categories"),
    prohibited_items: get("disbursement.prohibited_items"),
  };

  // ── _meta (idk / skipped tracking + attorney_review; mirrors gun-trust) ───────
  const idkFields: string[] = [];
  const skippedFields: string[] = [];
  for (const [fieldId, entry] of Object.entries(answers)) {
    if (entry.state === "idk") idkFields.push(fieldId);
    if (entry.state === "skipped") skippedFields.push(fieldId);
  }

  return {
    trust_family: "special-needs-trust",
    client,
    beneficiary,
    children: [],
    beneficiaries,
    fiduciaries,
    trust,
    firm: { ...FIRM_BLOCK },
    attorney: { full_name: "Patrick Nolan" }, // REQUIRED on SNTIntakeData
    notary: { name: "Erin Nolan", commission_expiration: "2028-09-14" },
    witnesses: [{ name: "Witness One" }, { name: "Witness Two" }],
    options,
    document: { date: today },
    schedule_a: ["Ten Dollars Cash"],
    // portal-only retained blocks (engine ignores unknown top-level keys)
    grantor,
    funding,
    disbursement,
    _meta: {
      matter_type: matterType,
      idk_fields: idkFields,
      skipped_fields: skippedFields,
      attorney_review: attorneyReview,
      serialized_at: new Date().toISOString(),
      engine_version: "1.0",
    },
  };
}

// ── Veterans Asset Protection Trust Serializer ───────────────────────────────
// Converts the flat AnswerMap into the VeteransIntakeData shape
// (engine/models.py:1094). Contract: engine/samples/vets-asset.json. Field map +
// divergences: recon-report-family-serializers.md.
//
// Load-bearing differences from gun-trust:
//   1. The portal collects ONE beneficiaries[] list (VT-4); the engine wants it
//      SPLIT — spouse → lifetime_beneficiaries[], others → beneficiaries[],
//      veteran_self dropped (recon #4).
//   2. VeteransPersonInfo has NO email field — client/spouse email is dropped
//      silently (recon #6).
//   3. Single initial_trustee → one-element trustees[] wrap (recon #5).
//   4. `attorney` is REQUIRED (stricter than gun-trust) — always emitted.

const VETS_CHILD_RELATIONSHIPS = new Set(["child", "adopted", "stepchild", "grandchild"]);

export function serializeVeteransTrust(
  answers: AnswerMap,
  matterType: string,
): Record<string, unknown> {
  const get = (key: string) => {
    const entry = answers[key];
    if (!entry || entry.state === "skipped") return undefined;
    if (entry.state === "idk") return "__IDK__";
    return entry.value;
  };

  const getRepeating = (key: string): RepeatingEntry[] => {
    const entry = answers[key];
    if (!entry || !Array.isArray(entry.value)) return [];
    return entry.value.filter((v): v is RepeatingEntry => typeof v === "object" && v !== null);
  };

  const getRepeatingFiduciaries = (key: string) =>
    getRepeating(key)
      .map((e) => ({
        name: (e.name as string) ?? "",
        address: (e.address as string) ?? "",
      }))
      .filter((e) => e.name.trim() !== "");

  const normalizeState = (v: unknown): unknown => {
    if (typeof v !== "string") return v;
    const match = US_STATES.find((s) => s.value === v);
    return match ? match.label : v;
  };

  const today = todayInFirmZone();
  const maritalStatus = get("client.marital_status") as string | undefined;

  // ── client (VeteransPersonInfo — HAS marital_status, NO email; recon #6) ──────
  const client: Record<string, unknown> = {
    prefix: get("client.prefix"),
    first_name: get("client.first_name"),
    last_name: get("client.last_name"),
    full_name: get("client.full_name"),
    suffix: get("client.suffix"),
    dob: get("client.dob"),
    ssn: get("client.ssn"),
    gender: get("client.gender"),
    is_us_citizen: get("client.is_us_citizen"),
    phone: get("client.phone"),
    street: get("client.address"),
    city: get("client.city"),
    state: normalizeState(get("client.state")),
    zip: get("client.zip"),
    county: get("client.county"),
    marital_status: maritalStatus,
    // client.email intentionally omitted — VeteransPersonInfo has no email (#6)
  };

  // ── spouse (only when Married; shared-3; NO email; same_address copies) ───────
  let spouse: Record<string, unknown> | null = null;
  if (maritalStatus === "Married") {
    const sameAddr = get("spouse.same_address") !== false;
    spouse = {
      prefix: get("spouse.prefix"),
      first_name: get("spouse.first_name"),
      last_name: get("spouse.last_name"),
      full_name: get("spouse.full_name"),
      dob: get("spouse.dob"),
      ssn: get("spouse.ssn"),
      gender: get("spouse.gender"),
      phone: get("spouse.phone"),
      is_us_citizen: get("spouse.is_us_citizen"),
      street: sameAddr ? get("client.address") : get("spouse.street"),
      city: sameAddr ? get("client.city") : get("spouse.city"),
      state: normalizeState(sameAddr ? get("client.state") : get("spouse.state")),
      zip: sameAddr ? get("client.zip") : get("spouse.zip"),
      county: sameAddr ? get("client.county") : get("spouse.county"),
      marital_status: "Married",
    };
  }

  // ── beneficiaries split (recon #4) ───────────────────────────────────────────
  // One portal list (VT-4) → spouse→lifetime_beneficiaries[], veteran_self
  // dropped, everyone else → beneficiaries[]. share_percent is NOT collected;
  // derive an equal split within each list.
  const rawBeneficiaries = getRepeating("beneficiaries");
  const toBeneficiaries = (entries: RepeatingEntry[]) => {
    const n = entries.length;
    return entries
      .map((e) => ({
        name: (e.name as string) ?? "",
        share_percent: n > 0 ? Math.round((100 / n) * 100) / 100 : 0,
        relationship: (e.relationship as string) ?? null,
      }))
      .filter((b) => b.name.trim() !== "");
  };
  const lifetimeBeneficiaries = toBeneficiaries(
    rawBeneficiaries.filter((e) => e.relationship === "spouse"),
  );
  const beneficiaries = toBeneficiaries(
    rawBeneficiaries.filter((e) => e.relationship !== "spouse" && e.relationship !== "veteran_self"),
  );

  // ── children (derived from child-relationship beneficiaries; recon) ──────────
  // VT collects no separate children list and no DOB on beneficiaries; ChildInfo
  // requires dob (str) so default it to "" (blank, not a validation error).
  const children = rawBeneficiaries
    .filter((e) => VETS_CHILD_RELATIONSHIPS.has(String(e.relationship ?? "")))
    .map((e) => ({
      name: (e.name as string) ?? "",
      dob: (e.dob as string) ?? "",
      relationship: (e.relationship as string) ?? "child",
    }))
    .filter((c) => c.name.trim() !== "");
  const hasChildren = children.length > 0;

  // ── guardian derivation (VT-4.5) ─────────────────────────────────────────────
  const guardianName = get("fiduciaries.guardian_person.name") as string | undefined;
  const hasGuardian = !!(guardianName && guardianName.trim() !== "" && guardianName !== "__IDK__");

  // ── fiduciaries (VeteransFiduciaries; single initial_trustee → trustees[] #5) ─
  const initialTrusteeName = get("fiduciaries.initial_trustee.name") as string | undefined;
  const trustees =
    initialTrusteeName && initialTrusteeName.trim() !== ""
      ? [{ name: initialTrusteeName, address: (get("fiduciaries.initial_trustee.address") as string) ?? "" }]
      : [];

  const fiduciaries: Record<string, unknown> = {
    trustees,
    successor_trustees: getRepeatingFiduciaries("fiduciaries.successor_trustees"),
  };
  if (hasGuardian) {
    fiduciaries.guardian = { name: guardianName, address: get("fiduciaries.guardian_person.address") };
  }
  // Portal-only fiduciary extras — no home on VeteransFiduciaries; retained.
  const initialTrusteePhone = get("fiduciaries.initial_trustee.phone");
  if (initialTrusteePhone !== undefined) fiduciaries.initial_trustee_phone = initialTrusteePhone;
  if (get("fiduciaries.guardian_person_successor.name")) {
    fiduciaries.guardian_person_successor = { name: get("fiduciaries.guardian_person_successor.name") };
  }
  if (get("fiduciaries.guardian_estate.name")) {
    fiduciaries.guardian_estate = {
      name: get("fiduciaries.guardian_estate.name"),
      address: get("fiduciaries.guardian_estate.address"),
    };
  }

  // ── trust (VeteransTrustInfo) ────────────────────────────────────────────────
  const trust: Record<string, unknown> = {
    name: get("trust.name"),
    date: (get("trust.date") as string) ?? today,
    grantor_term: (get("trust.grantor_term") as string) ?? "Grantor",
    trust_voice: "1st Person",
    situs_state: "Missouri",
  };

  // ── schedule_a (derived from assets[] — one string per asset; recon) ─────────
  const schedule_a = getRepeating("assets")
    .map((a) => String(a.description ?? "").trim())
    .filter((s) => s !== "");

  // ── options (VeteransOptions; derive has_children/has_guardian; retain extras) ─
  const options: Record<string, unknown> = {
    vets_variant: "vets-asset",
    has_children: hasChildren,
    has_guardian: hasGuardian,
    guardian_name: hasGuardian ? guardianName : undefined,
    distribution_method: "per stirpes",
    // Portal-only extras retained (VeteransOptions extra="allow") for staff review.
    lookback_acknowledgment: get("options.lookback_acknowledgment"),
    income_cap_awareness: get("options.income_cap_awareness"),
    monthly_allowance: get("options.monthly_allowance"),
    emergency_disbursement_threshold: get("options.emergency_disbursement_threshold"),
    trustee_discretion_level: get("options.trustee_discretion_level"),
    burial_flag: get("options.burial_flag"),
    military_honors: get("options.military_honors"),
    va_notification: get("options.va_notification"),
  };
  const marriageDate = get("options.marriage_date");
  if (marriageDate !== undefined) options.marriage_date = marriageDate;

  // ── veteran service data — portal-only (no engine home; recon), retained ──────
  const veteran = {
    service_branch: get("veteran.service_branch"),
    service_start_date: get("veteran.service_start_date"),
    service_end_date: get("veteran.service_end_date"),
    va_claim_number: get("veteran.va_claim_number"),
    disability_rating: get("veteran.disability_rating"),
    pension_type: get("veteran.pension_type"),
  };

  // ── _meta (idk / skipped tracking; mirrors gun-trust) ────────────────────────
  const idkFields: string[] = [];
  const skippedFields: string[] = [];
  for (const [fieldId, entry] of Object.entries(answers)) {
    if (entry.state === "idk") idkFields.push(fieldId);
    if (entry.state === "skipped") skippedFields.push(fieldId);
  }

  return {
    trust_family: "veterans-trust",
    client,
    spouse,
    children,
    beneficiaries,
    lifetime_beneficiaries: lifetimeBeneficiaries,
    fiduciaries,
    trust,
    firm: { ...FIRM_BLOCK },
    attorney: { full_name: "Patrick Nolan" }, // REQUIRED on VeteransIntakeData
    notary: { name: "Erin Nolan", commission_expiration: "2028-09-14" },
    witnesses: [{ name: "Witness One" }, { name: "Witness Two" }],
    options,
    document: { date: today },
    schedule_a,
    // portal-only retained block (engine ignores unknown top-level keys)
    veteran,
    _meta: {
      matter_type: matterType,
      idk_fields: idkFields,
      skipped_fields: skippedFields,
      serialized_at: new Date().toISOString(),
      engine_version: "1.0",
    },
  };
}

// ── Business serializers (LLC / Corp / Nonprofit) shared helpers ──────────────
// The three business families share BusinessPersonInfo (client / organizer /
// incorporator / member) and RegisteredAgentInfo shapes. These builders take the
// per-serializer `get` / `normalizeState` closures so each root serializer keeps
// the same inline-getter convention as the trust serializers above.
//
// Load-bearing recon rules encoded here:
//   - BusinessPersonInfo drops dob / ssn / is_us_citizen / marital_status; those
//     stay portal-only (recon shared-screen table).
//   - Repeating-group + registered-agent addresses are ONE portal text field; the
//     engine splits street/city/state/zip. Best-effort into `street`; empty
//     city/state/zip is acceptable, NOT a validation error (recon divergence #9).
//   - trust_family for the business set is NOT the portal slug: llc→business-llc,
//     corp→business-corp, nonprofit→business-nonprofit (recon #14 / edge case 2).
//   - NO `witnesses` on any of the three (recon #12 / edge case 4).

type BizGetter = (key: string) => unknown;
type BizStateNorm = (v: unknown) => unknown;

function makeBizGetters(answers: AnswerMap): {
  get: BizGetter;
  getRepeating: (key: string) => RepeatingEntry[];
  normalizeState: BizStateNorm;
} {
  const get: BizGetter = (key) => {
    const entry = answers[key];
    if (!entry || entry.state === "skipped") return undefined;
    if (entry.state === "idk") return "__IDK__";
    return entry.value;
  };
  const getRepeating = (key: string): RepeatingEntry[] => {
    const entry = answers[key];
    if (!entry || !Array.isArray(entry.value)) return [];
    return entry.value.filter((v): v is RepeatingEntry => typeof v === "object" && v !== null);
  };
  // BusinessPersonInfo / CompanyInfo / MemberInfo etc. have no state-code validator
  // (only PersonInfo/FirmInfo self-normalize) — normalize serializer-side (recon #11).
  const normalizeState: BizStateNorm = (v) => {
    if (typeof v !== "string") return v;
    const match = US_STATES.find((s) => s.value === v);
    return match ? match.label : v;
  };
  return { get, getRepeating, normalizeState };
}

// BusinessPersonInfo built from the shared client.* screens (recon: drops
// dob/ssn/is_us_citizen/marital_status — portal-only).
function buildBusinessClient(get: BizGetter, normalizeState: BizStateNorm): Record<string, unknown> {
  return {
    prefix: get("client.prefix"),
    first_name: get("client.first_name"),
    last_name: get("client.last_name"),
    full_name: get("client.full_name"),
    suffix: get("client.suffix"),
    gender: get("client.gender"),
    email: get("client.email"),
    phone: get("client.phone"),
    street: get("client.address"),
    city: get("client.city"),
    county: get("client.county"),
    state: normalizeState(get("client.state")),
    zip: get("client.zip"),
  };
}

// A BusinessPersonInfo derived from the client — LLC `organizer`, Corp
// `incorporator`, and the nonprofit `incorporators`/`founders` base. The samples
// render this as the client with a subset of address fields.
function buildBusinessPersonFromClient(get: BizGetter, normalizeState: BizStateNorm): Record<string, unknown> {
  return {
    prefix: get("client.prefix"),
    first_name: get("client.first_name"),
    last_name: get("client.last_name"),
    full_name: get("client.full_name"),
    suffix: get("client.suffix"),
    street: get("client.address"),
    city: get("client.city"),
    state: normalizeState(get("client.state")),
    zip: get("client.zip"),
  };
}

// RegisteredAgentInfo — the single-line portal address goes best-effort into
// `street` (recon divergence #9). Returns undefined when no agent name is given
// (registered_agent is Optional on all three roots).
function buildRegisteredAgent(get: BizGetter): Record<string, unknown> | undefined {
  const name = get("registered_agent.name") as string | undefined;
  if (!name || String(name).trim() === "" || name === "__IDK__") return undefined;
  return {
    name,
    title: "Registered Agent",
    street: get("registered_agent.address"),
  };
}

// Company (CompanyInfo) base shared by all three. Entity-type constants are
// injected by each root serializer (recon company-scaffold rows). Company address
// derives from the client address (samples render company address == client).
function buildCompanyBase(
  get: BizGetter,
  normalizeState: BizStateNorm,
  namePrefix: string,
  today: string,
): Record<string, unknown> {
  const state = normalizeState(get(`${namePrefix}.state`));
  return {
    name: get(`${namePrefix}.name`),
    state,
    formation_state: state,
    formation_date: (get(`${namePrefix}.formation_date`) as string) ?? today,
    purpose: get(`${namePrefix}.purpose`),
    street: get("client.address"),
    city: get("client.city"),
    county: get("client.county"),
    zip: get("client.zip"),
  };
}

// Coerce a portal number-or-string into a number (percentages, share counts).
function bizNumber(raw: unknown): number {
  if (typeof raw === "number") return raw;
  const n = parseFloat(String(raw ?? "0"));
  return isNaN(n) ? 0 : n;
}

// ── LLC Serializer ────────────────────────────────────────────────────────────
// Converts the flat AnswerMap into the LLCIntakeData shape (engine/models.py:1409).
// Contract: engine/samples/business-llc.json. Field map + divergences:
// recon-report-family-serializers.md §3.
//
// Load-bearing recon rules unique to LLC:
//   - `organizer` is derived from the client (sample organizer == client).
//   - `managers[]` has NO engine home (divergence #8) — retained portal-only.
//   - options.single_or_multi_member / tax_classification are translated from the
//     portal select values; management_type passes through (matches the Literal).

const LLC_SINGLE_MULTI_MAP: Record<string, string> = {
  single: "Single-Member",
  multi: "Multi-Member",
};
const LLC_TAX_MAP: Record<string, string> = {
  disregarded: "Disregarded Entity",
  partnership: "Partnership",
  s_corp: "S-Corporation",
  c_corp: "C-Corporation",
};

export function serializeLLC(answers: AnswerMap, matterType: string): Record<string, unknown> {
  const { get, getRepeating, normalizeState } = makeBizGetters(answers);
  const today = todayInFirmZone();

  // ── client (BusinessPersonInfo) ──────────────────────────────────────────────
  const client = buildBusinessClient(get, normalizeState);

  // ── company (CompanyInfo + LLC entity constants) ─────────────────────────────
  const company: Record<string, unknown> = {
    ...buildCompanyBase(get, normalizeState, "llc", today),
    entity_type: "LLC",
    state_agency_name: "Secretary of State",
    state_act: "Missouri Revised Statutes, Chapter 347",
    formation_document_title: "Articles of Organization",
  };

  // ── members[] (MemberInfo; single-line address→street, percentage→interest_pct) ─
  const members = getRepeating("members")
    .map((e) => {
      const name = (e.name as string) ?? "";
      return {
        name,
        full_name: name,
        member_type: "Individual",
        interest_pct: bizNumber(e.percentage),
        capital_contribution: e.capital_contribution != null ? String(e.capital_contribution) : undefined,
        contribution_type: "Cash",
        street: (e.address as string) ?? undefined,
      };
    })
    .filter((m) => m.name.trim() !== "");

  // ── registered_agent + organizer (organizer derived from client) ─────────────
  const registered_agent = buildRegisteredAgent(get);
  const organizer = buildBusinessPersonFromClient(get, normalizeState);

  // ── options (LLCOptions; translate selects, retain portal-only extras) ───────
  const singleMulti = get("options.single_or_multi_member") as string | undefined;
  const taxElection = get("options.tax_election") as string | undefined;
  const options: Record<string, unknown> = {
    management_type: (get("options.management_type") as string) ?? "member-managed",
    single_or_multi_member: (singleMulti && LLC_SINGLE_MULTI_MAP[singleMulti]) || "Single-Member",
    tax_classification: (taxElection && LLC_TAX_MAP[taxElection]) || "Disregarded Entity",
    operating_agreement_version: "Full",
    // Portal-only extras retained (LLCOptions extra="allow") for staff review.
    profit_loss_allocation: get("options.profit_loss_allocation"),
    distribution_frequency: get("options.distribution_frequency"),
    fiscal_year_end: get("options.fiscal_year_end"),
    right_of_first_refusal: get("options.right_of_first_refusal"),
    drag_along: get("options.drag_along"),
    tag_along: get("options.tag_along"),
    prohibited_transfers: get("options.prohibited_transfers"),
    dissolution_triggers: get("options.dissolution_triggers"),
    buyout_formula: get("options.buyout_formula"),
    valuation_method: get("options.valuation_method"),
    ancillary_documents: get("options.ancillary_documents"),
    additional_notes: get("options.additional_notes"),
  };

  // ── managers[] — no engine home (divergence #8); retained portal-only ─────────
  const managers = getRepeating("managers");

  // ── _meta (idk / skipped tracking; mirrors the trust serializers) ─────────────
  const idkFields: string[] = [];
  const skippedFields: string[] = [];
  for (const [fieldId, entry] of Object.entries(answers)) {
    if (entry.state === "idk") idkFields.push(fieldId);
    if (entry.state === "skipped") skippedFields.push(fieldId);
  }

  const out: Record<string, unknown> = {
    trust_family: "business-llc",
    client,
    company,
    members,
    registered_agent,
    organizer,
    firm: { ...FIRM_BLOCK },
    attorney: { full_name: "Patrick Nolan" }, // REQUIRED on LLCIntakeData
    notary: { name: "Erin Nolan", commission_expiration: "2028-09-14" },
    options,
    document: { date: today },
    // portal-only retained block (engine ignores unknown top-level keys)
    managers,
    _meta: {
      matter_type: matterType,
      idk_fields: idkFields,
      skipped_fields: skippedFields,
      serialized_at: new Date().toISOString(),
      engine_version: "1.0",
    },
  };
  return out;
}

// ── Corp Serializer ─────────────────────────────────────────────────────────
// Converts the flat AnswerMap into the CorpIntakeData shape (engine/models.py:1425).
// Contract: engine/samples/business-corp.json. Field map + divergences:
// recon-report-family-serializers.md §4.
//
// Load-bearing recon rules unique to Corp:
//   - `incorporator` is derived from the client.
//   - Stock is DERIVED: stock.authorized_shares → options.shares_authorized +
//     stock_classes[].total_shares; stock.par_value ("$0.001") parsed to a number;
//     stock.classes (multi-select common/preferred) → StockClassInfo entries.
//   - director term_years and officer address have no engine field — retained
//     portal-only per entry (recon §4 divergences).

// Capitalize a portal share-class value (common/preferred) for the engine.
function corpShareClass(v: unknown): string {
  return String(v ?? "common").toLowerCase() === "preferred" ? "Preferred" : "Common";
}
// Parse a par-value string like "$0.001" into a number; null when non-numeric
// (e.g. "No par value").
function corpParseParValue(v: unknown): number | null {
  if (typeof v === "number") return v;
  if (typeof v !== "string") return null;
  const cleaned = v.replace(/[^0-9.]/g, "");
  if (cleaned === "" || cleaned === ".") return null;
  const n = parseFloat(cleaned);
  return isNaN(n) ? null : n;
}

export function serializeCorp(answers: AnswerMap, matterType: string): Record<string, unknown> {
  const { get, getRepeating, normalizeState } = makeBizGetters(answers);
  const today = todayInFirmZone();

  // ── client (BusinessPersonInfo) ──────────────────────────────────────────────
  const client = buildBusinessClient(get, normalizeState);

  // ── company (CompanyInfo + Corp entity constants) ────────────────────────────
  const company: Record<string, unknown> = {
    ...buildCompanyBase(get, normalizeState, "corp", today),
    entity_type: "Corporation",
    state_agency_name: "Secretary of State",
    state_act: "General and Business Corporation Law of Missouri",
    formation_document_title: "Articles of Incorporation",
  };

  // ── shareholders[] (ShareholderInfo; address→street, shares int, class cap) ───
  const shareholders = getRepeating("shareholders")
    .map((e) => {
      const name = (e.name as string) ?? "";
      return {
        name,
        full_name: name,
        shares: Math.round(bizNumber(e.shares)),
        share_class: corpShareClass(e.share_class),
        street: (e.address as string) ?? undefined,
      };
    })
    .filter((s) => s.name.trim() !== "");

  // ── directors[] (DirectorInfo; term_years retained portal-only per entry) ─────
  const directors = getRepeating("directors")
    .map((e) => {
      const name = (e.name as string) ?? "";
      return {
        name,
        full_name: name,
        street: (e.address as string) ?? undefined,
        term_years: e.term_years, // portal-only (no DirectorInfo field); engine ignores
      };
    })
    .filter((d) => d.name.trim() !== "");

  // ── officers[] (OfficerInfo; address retained portal-only per entry) ──────────
  const officers = getRepeating("officers")
    .map((e) => {
      const name = (e.name as string) ?? "";
      return {
        name,
        full_name: name,
        title: (e.title as string) ?? "President",
        address: (e.address as string) ?? undefined, // portal-only (OfficerInfo has no address)
      };
    })
    .filter((o) => o.name.trim() !== "");

  // ── incorporator (derived from client) + registered_agent ────────────────────
  const incorporator = buildBusinessPersonFromClient(get, normalizeState);
  const registered_agent = buildRegisteredAgent(get);

  // ── stock derivation → options.stock_classes[] + shares_authorized (recon §4) ─
  const authorizedShares = Math.round(bizNumber(get("stock.authorized_shares")));
  const parValue = corpParseParValue(get("stock.par_value"));
  const rawClasses = get("stock.classes");
  const classList = Array.isArray(rawClasses) && rawClasses.length > 0 ? rawClasses : ["common"];
  const stockClasses = classList.map((c) => {
    const className = corpShareClass(c);
    return {
      class_name: className,
      total_shares: authorizedShares > 0 ? authorizedShares : 1000,
      par_value: parValue,
      has_par_value: parValue !== null,
      is_voting: className === "Common", // common votes; preferred non-voting default (judgment call)
    };
  });

  // ── options (CorpOptions; derive stock + governance, retain portal-only) ──────
  const options: Record<string, unknown> = {
    tax_classification: "C-Corporation",
    stock_classes: stockClasses,
    shares_authorized: authorizedShares > 0 ? authorizedShares : undefined,
    specific_number_of_directors: directors.length > 0,
    number_of_directors: directors.length > 0 ? directors.length : undefined,
    shareholder_action_without_meeting: get("governance.written_consent") !== false,
    // Portal-only extras retained (CorpOptions extra="allow") for staff review.
    annual_meeting_month: get("governance.annual_meeting_month"),
    quorum_percentage: get("governance.quorum_percentage"),
    voting_threshold: get("governance.voting_threshold"),
    buy_sell_agreement: get("options.buy_sell_agreement"),
    triggering_events: get("options.triggering_events"),
    valuation_method: get("options.valuation_method"),
    funding_mechanism: get("options.funding_mechanism"),
    ancillary_documents: get("options.ancillary_documents"),
    additional_notes: get("options.additional_notes"),
    par_value_raw: get("stock.par_value"),
  };

  // ── _meta ─────────────────────────────────────────────────────────────────────
  const idkFields: string[] = [];
  const skippedFields: string[] = [];
  for (const [fieldId, entry] of Object.entries(answers)) {
    if (entry.state === "idk") idkFields.push(fieldId);
    if (entry.state === "skipped") skippedFields.push(fieldId);
  }

  return {
    trust_family: "business-corp",
    client,
    company,
    shareholders,
    directors,
    officers,
    incorporator,
    registered_agent,
    firm: { ...FIRM_BLOCK },
    attorney: { full_name: "Patrick Nolan" }, // REQUIRED on CorpIntakeData
    notary: { name: "Erin Nolan", commission_expiration: "2028-09-14" },
    options,
    document: { date: today },
    _meta: {
      matter_type: matterType,
      idk_fields: idkFields,
      skipped_fields: skippedFields,
      serialized_at: new Date().toISOString(),
      engine_version: "1.0",
    },
  };
}

// ── Nonprofit Serializer ─────────────────────────────────────────────────────
// Converts the flat AnswerMap into the NonprofitIntakeData shape
// (engine/models.py:1443). Contract: engine/samples/business-nonprofit.json.
// Field map + divergences: recon-report-family-serializers.md §5.
//
// Load-bearing recon rules unique to Nonprofit:
//   - `incorporators` / `founders` are derived from the client (portal collects no
//     separate list).
//   - NonprofitIntakeData has NO `officers` field (divergence #7): the portal
//     officers[] are retained portal-only, and `secretary` is derived from the
//     officer whose title is Secretary.
//   - board_members[] map to DirectorInfo; title + term_years have no engine field
//     and are retained portal-only per entry.

export function serializeNonprofit(answers: AnswerMap, matterType: string): Record<string, unknown> {
  const { get, getRepeating, normalizeState } = makeBizGetters(answers);
  const today = todayInFirmZone();

  // ── client (BusinessPersonInfo) ──────────────────────────────────────────────
  const client = buildBusinessClient(get, normalizeState);

  // ── company (CompanyInfo + Nonprofit entity constants) ───────────────────────
  const company: Record<string, unknown> = {
    ...buildCompanyBase(get, normalizeState, "nonprofit", today),
    entity_type: "Nonprofit Corporation",
    state_agency_name: "Secretary of State",
    state_act: "Missouri Nonprofit Corporation Act",
    formation_document_title: "Articles of Incorporation",
  };
  // nonprofit.mission has no CompanyInfo field — retained portal-only on company.
  company.mission = get("nonprofit.mission");

  // ── board_members[] (DirectorInfo; title/term_years retained portal-only) ─────
  const boardMembers = getRepeating("board_members")
    .map((e) => {
      const name = (e.name as string) ?? "";
      return {
        name,
        full_name: name,
        street: (e.address as string) ?? undefined,
        title: e.title, // portal-only (DirectorInfo has no title); engine ignores
        term_years: e.term_years, // portal-only
      };
    })
    .filter((b) => b.name.trim() !== "");

  // ── officers[] — no engine field (divergence #7); retained portal-only + used
  //    to derive `secretary` (the officer whose title is Secretary). ────────────
  const officers = getRepeating("officers")
    .map((e) => ({
      name: (e.name as string) ?? "",
      title: (e.title as string) ?? "",
      address: (e.address as string) ?? undefined,
    }))
    .filter((o) => o.name.trim() !== "");
  const secretaryOfficer = officers.find((o) => o.title === "Secretary");
  const secretary = secretaryOfficer
    ? { full_name: secretaryOfficer.name, street: secretaryOfficer.address }
    : undefined;

  // ── incorporators / founders (derived from client) + registered_agent ────────
  const incorporators = [buildBusinessPersonFromClient(get, normalizeState)];
  const founders = [buildBusinessPersonFromClient(get, normalizeState)];
  const registered_agent = buildRegisteredAgent(get);

  // ── options (NonprofitOptions; map governing_board_label + quorum, retain) ────
  const options: Record<string, unknown> = {
    governing_board_label: (get("options.governing_board_label") as string) ?? "Board of Directors",
    quorum_definition: get("governance.quorum_requirement") ?? "a majority of the governing board members",
    initial_board_count: boardMembers.length > 0 ? boardMembers.length : undefined,
    include_board_names: boardMembers.length > 0,
    // Portal-only extras retained (NonprofitOptions extra="allow") for staff review.
    tax_exempt_type: get("options.tax_exempt_type"),
    organization_type: get("options.organization_type"),
    meeting_frequency: get("governance.meeting_frequency"),
    officer_term_years: get("governance.officer_term_years"),
    conflict_of_interest_policy: get("governance.conflict_of_interest_policy"),
    dissolution_recipient_org_name: get("dissolution.recipient_org_name"),
    dissolution_recipient_org_ein: get("dissolution.recipient_org_ein"),
  };

  // ── _meta ─────────────────────────────────────────────────────────────────────
  const idkFields: string[] = [];
  const skippedFields: string[] = [];
  for (const [fieldId, entry] of Object.entries(answers)) {
    if (entry.state === "idk") idkFields.push(fieldId);
    if (entry.state === "skipped") skippedFields.push(fieldId);
  }

  return {
    trust_family: "business-nonprofit",
    client,
    company,
    incorporators,
    board_members: boardMembers,
    founders,
    registered_agent,
    secretary,
    firm: { ...FIRM_BLOCK },
    attorney: { full_name: "Patrick Nolan" }, // REQUIRED on NonprofitIntakeData
    notary: { name: "Erin Nolan", commission_expiration: "2028-09-14" },
    options,
    document: { date: today },
    // portal-only retained block (engine ignores unknown top-level keys)
    officers,
    _meta: {
      matter_type: matterType,
      idk_fields: idkFields,
      skipped_fields: skippedFields,
      serialized_at: new Date().toISOString(),
      engine_version: "1.0",
    },
  };
}
