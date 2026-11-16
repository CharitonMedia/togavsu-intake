"use client";

interface EmergencyBannerProps {
  isEmergency: boolean;
}

export function EmergencyBanner({ isEmergency }: EmergencyBannerProps) {
  if (!isEmergency) return null;

  return (
    <div className="rounded-md bg-danger-50 border border-danger-50 p-3 mb-4">
      <div className="flex items-start gap-2">
        <span className="text-danger-600 text-lg leading-none">!</span>
        <div>
          <h3 className="text-sm font-medium text-danger-700">Emergency Priority</h3>
          <p className="mt-0.5 text-xs text-danger-700">
            This matter is flagged as emergency. Please complete all sections as thoroughly as
            possible before your consultation.
          </p>
        </div>
      </div>
    </div>
  );
}
