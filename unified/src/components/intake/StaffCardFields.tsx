"use client";

/**
 * StaffCardFields — real AffiniPay/LawPay hosted fields for the staff phone-intake page.
 *
 * Ports the proven init/tokenization pattern from the intake portal's PaymentForm
 * (cdn.affinipay.com/hostedfields/1.5.3, initializeFields, getPaymentToken). The
 * card number and CVV are AffiniPay iframes mounted into #staff-card-number-field
 * and #staff-cvv-field; card data never touches our servers. Exp month/year and
 * billing address/zip are owned here. Name + email come from the caller section.
 *
 * Parent gets the payment token by calling the imperative handle's getToken();
 * readiness is reported via onReadyChange so the parent can gate submit.
 */

import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useRef,
  useState,
} from "react";

declare global {
  interface Window {
    AffiniPay?: {
      HostedFields: {
        initializeFields: (
          config: HostedFieldsConfig,
          callback: (state: HostedFieldsState) => void,
        ) => HostedFieldsInstance;
      };
    };
  }
}

interface HostedFieldsConfig {
  publicKey: string;
  fields: Array<{
    selector: string;
    input: { type: string; css?: Record<string, string | Record<string, string>> };
  }>;
}

interface HostedFieldsState {
  isReady: boolean;
  fields: Array<{ selector: string; token?: string; error?: string }>;
}

interface HostedFieldsInstance {
  getPaymentToken: (formData: {
    name: string;
    email: string;
    address1: string;
    postal_code: string;
    exp_month: string;
    exp_year: string;
  }) => Promise<{ id: string }>;
  getState: () => HostedFieldsState | null;
}

export interface StaffCardFieldsHandle {
  /** Tokenize the entered card. Throws on failure with a human-readable message. */
  getToken: () => Promise<string>;
}

const boxStyle: React.CSSProperties = {
  height: 36,
  border: "1px solid var(--stone-200)",
  borderRadius: 4,
  background: "white",
  overflow: "hidden",
};

const inputStyle: React.CSSProperties = {
  height: 36,
  border: "1px solid var(--stone-200)",
  borderRadius: 4,
  padding: "0 10px",
  fontSize: 13,
  width: "100%",
  boxSizing: "border-box",
};

export const StaffCardFields = forwardRef<
  StaffCardFieldsHandle,
  { name: string; email: string; onReadyChange?: (ready: boolean) => void }
>(function StaffCardFields({ name, email, onReadyChange }, ref) {
  const [sdkLoaded, setSdkLoaded] = useState(false);
  const [fieldsReady, setFieldsReady] = useState(false);
  const [initError, setInitError] = useState<string | null>(null);

  const hostedFieldsRef = useRef<HostedFieldsInstance | null>(null);
  const initAttempted = useRef(false);
  const addressRef = useRef<HTMLInputElement>(null);
  const zipRef = useRef<HTMLInputElement>(null);
  const expMonthRef = useRef<HTMLSelectElement>(null);
  const expYearRef = useRef<HTMLSelectElement>(null);

  useEffect(() => {
    onReadyChange?.(fieldsReady);
  }, [fieldsReady, onReadyChange]);

  // Load the AffiniPay hosted-fields SDK once.
  useEffect(() => {
    if (document.getElementById("affinipay-sdk")) {
      setSdkLoaded(true);
      return;
    }
    const script = document.createElement("script");
    script.id = "affinipay-sdk";
    script.src = "https://cdn.affinipay.com/hostedfields/1.5.3/fieldGen_1.5.3.js";
    script.async = true;
    script.onload = () => setSdkLoaded(true);
    script.onerror = () => setInitError("PAY-101: card SDK failed to load");
    document.head.appendChild(script);
  }, []);

  // Initialize fields once the SDK is on window.
  useEffect(() => {
    if (!sdkLoaded || initAttempted.current) return;

    const tryInit = (attempt: number) => {
      if (!window.AffiniPay?.HostedFields) {
        if (attempt < 15) {
          setTimeout(() => tryInit(attempt + 1), 300);
          return;
        }
        setInitError("PAY-102: card SDK did not attach");
        return;
      }

      initAttempted.current = true;
      const publicKey = process.env.NEXT_PUBLIC_LAWPAY_PUBLIC_KEY;
      if (!publicKey) {
        setInitError("PAY-103: NEXT_PUBLIC_LAWPAY_PUBLIC_KEY missing");
        return;
      }

      const fieldCss = {
        "font-family": "system-ui, -apple-system, sans-serif",
        "font-size": "13px",
        color: "#1f2937",
        "::placeholder": { color: "#9ca3af" },
      };

      const config: HostedFieldsConfig = {
        publicKey,
        fields: [
          { selector: "#staff-card-number-field", input: { type: "credit_card_number", css: fieldCss } },
          { selector: "#staff-cvv-field", input: { type: "cvv", css: fieldCss } },
        ],
      };

      try {
        hostedFieldsRef.current = window.AffiniPay.HostedFields.initializeFields(
          config,
          (state) => setFieldsReady(state.isReady),
        );
      } catch (err) {
        setInitError("PAY-104: " + (err instanceof Error ? err.message : String(err)));
      }
    };

    tryInit(0);
  }, [sdkLoaded]);

  const getToken = useCallback(async (): Promise<string> => {
    if (!hostedFieldsRef.current || !fieldsReady) {
      throw new Error("Card fields are not ready yet.");
    }
    if (!expMonthRef.current?.value || !expYearRef.current?.value) {
      throw new Error("Select the card expiration month and year.");
    }
    const token = await hostedFieldsRef.current.getPaymentToken({
      name: name || "",
      email: email || "",
      address1: addressRef.current?.value || "",
      postal_code: zipRef.current?.value || "",
      exp_month: expMonthRef.current.value,
      exp_year: expYearRef.current.value,
    });
    return token.id;
  }, [fieldsReady, name, email]);

  useImperativeHandle(ref, () => ({ getToken }), [getToken]);

  const currentYear = new Date().getFullYear();

  return (
    <div style={{ border: "1px solid var(--stone-200)", borderRadius: 6, padding: 16, background: "white" }}>
      <div style={{ fontSize: 12, color: "var(--stone-600)", marginBottom: 10 }}>
        Card fields processed by AffiniPay LawPay. Not stored on our servers.
      </div>

      <label style={{ display: "block", fontSize: 11, fontWeight: 500, color: "var(--stone-700)", marginBottom: 4 }}>
        Card number
      </label>
      <div id="staff-card-number-field" style={{ ...boxStyle, marginBottom: 10 }} />

      <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr 1fr", gap: 8, marginBottom: 10 }}>
        <div>
          <label style={{ display: "block", fontSize: 11, fontWeight: 500, color: "var(--stone-700)", marginBottom: 4 }}>Month</label>
          <select ref={expMonthRef} defaultValue="" style={{ ...inputStyle, fontSize: 12 }}>
            <option value="">MM</option>
            {Array.from({ length: 12 }, (_, i) => {
              const m = String(i + 1).padStart(2, "0");
              return <option key={m} value={m}>{m}</option>;
            })}
          </select>
        </div>
        <div>
          <label style={{ display: "block", fontSize: 11, fontWeight: 500, color: "var(--stone-700)", marginBottom: 4 }}>Year</label>
          <select ref={expYearRef} defaultValue="" style={{ ...inputStyle, fontSize: 12 }}>
            <option value="">YYYY</option>
            {Array.from({ length: 12 }, (_, i) => {
              const y = currentYear + i;
              return <option key={y} value={String(y)}>{y}</option>;
            })}
          </select>
        </div>
        <div>
          <label style={{ display: "block", fontSize: 11, fontWeight: 500, color: "var(--stone-700)", marginBottom: 4 }}>CVV</label>
          <div id="staff-cvv-field" style={boxStyle} />
        </div>
      </div>

      <div style={{ display: "grid", gridTemplateColumns: "2fr 1fr", gap: 8 }}>
        <div>
          <label style={{ display: "block", fontSize: 11, fontWeight: 500, color: "var(--stone-700)", marginBottom: 4 }}>Billing address</label>
          <input ref={addressRef} type="text" placeholder="123 Main St" style={inputStyle} />
        </div>
        <div>
          <label style={{ display: "block", fontSize: 11, fontWeight: 500, color: "var(--stone-700)", marginBottom: 4 }}>Billing zip</label>
          <input ref={zipRef} type="text" inputMode="numeric" maxLength={10} placeholder="63501" style={inputStyle} />
        </div>
      </div>

      {!fieldsReady && !initError && (
        <div style={{ fontSize: 11, color: "var(--stone-400)", marginTop: 8 }}>Loading secure card fields…</div>
      )}
      {initError && (
        <div style={{ fontSize: 11, color: "var(--copper-800)", marginTop: 8 }}>
          {initError}. Card payment is unavailable; take the payment another way or call support.
        </div>
      )}
    </div>
  );
});
