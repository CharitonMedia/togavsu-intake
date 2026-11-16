import OpenAIPixel from "@/components/OpenAIPixel";

/**
 * Segment layout whose only job is to scope the OpenAI Ads pixel to the public
 * intake surface (Patrick 2026-08-20). See src/components/OpenAIPixel.tsx for
 * why it is not in the root layout. Renders children untouched otherwise.
 */
export default function IntakeLayout({
  children,
}: Readonly<{ children: React.ReactNode }>) {
  return (
    <>
      {children}
      <OpenAIPixel />
    </>
  );
}
