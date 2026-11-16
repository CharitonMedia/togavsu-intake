"use client";

import { useState, useEffect, useCallback, useRef } from "react";

interface SessionGuardProps {
  matterId: string;
  onSave: () => Promise<void>;
  children: React.ReactNode;
}

const IDLE_WARNING_MS = 15 * 60 * 1000;  // 15 minutes
const IDLE_LOCK_MS = 20 * 60 * 1000;     // 20 minutes
const HARD_TIMEOUT_MS = 4 * 60 * 60 * 1000; // 4 hours
const HEARTBEAT_INTERVAL_MS = 5 * 60 * 1000; // 5 minutes

export function SessionGuard({ matterId, onSave, children }: SessionGuardProps) {
  const [showWarning, setShowWarning] = useState(false);
  const [locked, setLocked] = useState(false);
  const [remainingSeconds, setRemainingSeconds] = useState(0);
  const [mountedAt] = useState(() => Date.now());
  const lastActivityRef = useRef(mountedAt);
  const sessionStartRef = useRef(mountedAt);

  const resetActivity = useCallback(() => {
    lastActivityRef.current = Date.now();
    if (showWarning) setShowWarning(false);
  }, [showWarning]);

  // Track user activity
  useEffect(() => {
    const events = ["mousedown", "keydown", "scroll", "touchstart"];
    const handler = () => {
      lastActivityRef.current = Date.now();
      if (showWarning) setShowWarning(false);
    };
    events.forEach((e) => document.addEventListener(e, handler, { passive: true }));
    return () => events.forEach((e) => document.removeEventListener(e, handler));
  }, [showWarning]);

  // Idle timeout check (every 10 seconds)
  useEffect(() => {
    const interval = setInterval(() => {
      const idle = Date.now() - lastActivityRef.current;
      const sessionAge = Date.now() - sessionStartRef.current;

      // Hard timeout
      if (sessionAge >= HARD_TIMEOUT_MS) {
        onSave().finally(() => setLocked(true));
        clearInterval(interval);
        return;
      }

      // Idle lock
      if (idle >= IDLE_LOCK_MS) {
        onSave().finally(() => setLocked(true));
        clearInterval(interval);
        return;
      }

      // Idle warning
      if (idle >= IDLE_WARNING_MS && !showWarning) {
        setShowWarning(true);
        const remaining = Math.ceil((IDLE_LOCK_MS - idle) / 1000);
        setRemainingSeconds(remaining);
      } else if (showWarning) {
        const remaining = Math.ceil((IDLE_LOCK_MS - idle) / 1000);
        setRemainingSeconds(Math.max(0, remaining));
      }
    }, 10_000);

    return () => clearInterval(interval);
  }, [showWarning, onSave]);

  // Heartbeat
  useEffect(() => {
    const interval = setInterval(async () => {
      try {
        await fetch(`/api/matters/${matterId}/heartbeat`);
      } catch {
        // Heartbeat failure is non-critical
      }
    }, HEARTBEAT_INTERVAL_MS);
    return () => clearInterval(interval);
  }, [matterId]);

  if (locked) {
    return (
      <div className="fixed inset-0 z-50 flex items-center justify-center bg-stone-950/50 backdrop-blur-sm">
        <div className="rounded-lg bg-white p-8 shadow-xl max-w-md text-center">
          <h2 className="text-lg font-semibold text-stone-950">Session Timed Out</h2>
          <p className="mt-2 text-sm text-stone-600">
            Your session has been locked due to inactivity. Your answers have been saved.
          </p>
          <button
            onClick={() => window.location.reload()}
            className="mt-4 rounded-md bg-copper-600 px-4 py-2 text-sm font-medium text-copper-50 hover:bg-copper-800"
          >
            Resume Session
          </button>
        </div>
      </div>
    );
  }

  return (
    <>
      {showWarning && (
        <div className="fixed top-0 left-0 right-0 z-40 bg-amber-50 border-b border-amber-200 px-4 py-3 text-center">
          <p className="text-sm text-amber-800">
            Your session will lock in{" "}
            <span className="font-semibold">{remainingSeconds}</span> seconds due to inactivity.
          </p>
          <button
            onClick={resetActivity}
            className="ml-2 text-sm font-medium text-amber-700 underline hover:text-amber-900"
          >
            I&apos;m still here
          </button>
        </div>
      )}
      {children}
    </>
  );
}
