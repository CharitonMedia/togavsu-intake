"use client";

import type { AnswerEntry, FieldValue, ScreenDef } from "../definitions/types";
import { isFieldVisible } from "./conditions";
import { FieldRenderer } from "./field-renderer";

interface ScreenRendererProps {
  screen: ScreenDef;
  answers: Record<string, AnswerEntry>;
  matterType: string;
  matterId: string;
  onSet: (fieldId: string, value: FieldValue) => void;
  onIdk: (fieldId: string) => void;
}

export function ScreenRenderer({ screen, answers, matterType, matterId, onSet, onIdk }: ScreenRendererProps) {
  // For gated screens, if the gate is answered "No", show collapsed state
  const gateField = screen.isGated ? screen.fields[0] : null;
  const gateEntry = gateField ? answers[gateField.id] : undefined;
  const gateValue = gateEntry?.value;
  const isGateClosed = screen.isGated && gateValue === false;

  return (
    <div className="space-y-6">
      <div>
        <h2 className="text-xl font-semibold text-stone-950">{screen.title}</h2>
        {screen.description && (
          <p className="mt-1 text-sm text-stone-600">{screen.description}</p>
        )}
      </div>

      <div className="space-y-5">
        {screen.fields.map((field, idx) => {
          // For gated screens, always show the gate question (first field)
          // Hide all other fields if gate is closed
          if (screen.isGated && idx > 0 && isGateClosed) return null;

          // Check field-level conditional visibility
          if (!isFieldVisible(field, answers, matterType)) return null;

          const entry = answers[field.id];
          return (
            <FieldRenderer
              key={field.id}
              field={field}
              entry={entry}
              onSet={onSet}
              onIdk={onIdk}
              answers={answers}
              matterType={matterType}
              matterId={matterId}
            />
          );
        })}
      </div>

      {isGateClosed && (
        <p className="text-sm text-stone-400 italic">
          Section skipped based on your answer above.
        </p>
      )}
    </div>
  );
}
