"use client";

import { useEffect, useMemo, type MutableRefObject } from "react";
import { loadStripe } from "@stripe/stripe-js";
import { Elements, PaymentElement, useElements, useStripe } from "@stripe/react-stripe-js";

/**
 * Stripe card entry, presented in-page on the intake confirm-and-pay step.
 *
 * This replaces the AffiniPay hosted fields. Stripe's fields accept browser
 * autofill, which AffiniPay's did not; that failure is what stopped every
 * self-service consultation booking.
 *
 * Deferred intent mode: the Element renders before a PaymentIntent exists, so
 * the client can fill the card while the lead and calendar hold are still being
 * created. The intent is minted at submit time, once the hold is placed.
 */

export type ConfirmResult = { paymentIntentId?: string; error?: string };
export type BillingDetails = {
  name: string;
  email: string;
  address1: string;
  city: string;
  state: string;
  postalCode: string;
};
export type ConfirmFn = (args: {
  getClientSecret: () => Promise<string>;
  billing: BillingDetails;
}) => Promise<ConfirmResult>;

const stripePromise = (() => {
  const key = process.env.NEXT_PUBLIC_STRIPE_PUBLISHABLE_KEY;
  return key ? loadStripe(key) : null;
})();

function CardInner({ confirmRef }: { confirmRef: MutableRefObject<ConfirmFn | null> }) {
  const stripe = useStripe();
  const elements = useElements();

  useEffect(() => {
    if (!stripe || !elements) {
      confirmRef.current = null;
      return;
    }

    confirmRef.current = async ({ getClientSecret, billing }) => {
      // Validate the card locally first; this surfaces field errors without a
      // round trip and without creating an intent we would have to abandon.
      const submitResult = await elements.submit();
      if (submitResult.error) {
        return { error: submitResult.error.message ?? "Please check your card details." };
      }

      let clientSecret: string;
      try {
        clientSecret = await getClientSecret();
      } catch (err) {
        return {
          error: err instanceof Error ? err.message : "Could not start the payment.",
        };
      }

      const { error, paymentIntent } = await stripe.confirmPayment({
        elements,
        clientSecret,
        redirect: "if_required",
        confirmParams: {
          // The Element is configured not to ask for these, so the name, email,
          // and address the client already gave us upstream are supplied here.
          payment_method_data: {
            billing_details: {
              name: billing.name,
              email: billing.email,
              // Stripe requires the WHOLE address object when the Element is
              // told not to collect it. Omitting any part, state included,
              // fails the confirm call before the card is ever charged.
              address: {
                line1: billing.address1,
                line2: null,
                city: billing.city,
                state: billing.state,
                postal_code: billing.postalCode,
                country: "US",
              },
            },
          },
        },
      });

      if (error) {
        return { error: error.message ?? "Payment failed. Please try again." };
      }
      if (!paymentIntent || paymentIntent.status !== "succeeded") {
        return { error: "Payment did not complete. Please try again." };
      }
      return { paymentIntentId: paymentIntent.id };
    };

    return () => {
      confirmRef.current = null;
    };
  }, [stripe, elements, confirmRef]);

  // Card fields only. Name and address are collected by our own form above, so
  // suppressing them here avoids asking the client for the same data twice.
  return (
    <PaymentElement
      options={{
        layout: "tabs",
        fields: { billingDetails: { name: "never", email: "never", address: "never" } },
      }}
    />
  );
}

export default function StripeCardSection({
  amountCents,
  confirmRef,
}: {
  amountCents: number;
  confirmRef: MutableRefObject<ConfirmFn | null>;
}) {
  const options = useMemo(
    () =>
      ({
        mode: "payment" as const,
        amount: amountCents,
        currency: "usd",
        paymentMethodTypes: ["card"],
        appearance: {
          variables: {
            fontFamily: "var(--app-font-body)",
            fontSizeBase: "14px",
            colorText: "#2C2822",
            colorTextPlaceholder: "#B5AE9F",
            colorPrimary: "#2C2822",
            borderRadius: "6px",
          },
        },
      }),
    [amountCents],
  );

  if (!stripePromise) {
    return (
      <div className="rounded-md border border-copper-600/30 bg-copper-50 px-3 py-2.5 text-[13px] text-copper-800">
        Payment is temporarily unavailable. Please call the office to book.
      </div>
    );
  }

  return (
    // Keying on the amount remounts Elements when the tier changes, so an
    // emergency booking never confirms against a standard-fee intent.
    <Elements key={amountCents} stripe={stripePromise} options={options}>
      <CardInner confirmRef={confirmRef} />
    </Elements>
  );
}
