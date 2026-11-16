/**
 * IndexedDB-based offline save queue.
 * When the server is unreachable, answers are queued in IndexedDB
 * and synced when connectivity resumes.
 */

const DB_NAME = "nolan_questionnaire";
const STORE_NAME = "pending_saves";
const DB_VERSION = 1;

interface PendingSave {
  id?: number;
  matterId: string;
  answers: Record<string, { value: unknown; state: string }>;
  currentScreenId: string | null;
  timestamp: number;
}

function openDB(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open(DB_NAME, DB_VERSION);
    request.onupgradeneeded = () => {
      const db = request.result;
      if (!db.objectStoreNames.contains(STORE_NAME)) {
        db.createObjectStore(STORE_NAME, { keyPath: "id", autoIncrement: true });
      }
    };
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

export async function queueOfflineSave(
  matterId: string,
  answers: Record<string, { value: unknown; state: string }>,
  currentScreenId: string | null,
): Promise<void> {
  try {
    const db = await openDB();
    const tx = db.transaction(STORE_NAME, "readwrite");
    const store = tx.objectStore(STORE_NAME);
    const entry: PendingSave = {
      matterId,
      answers,
      currentScreenId,
      timestamp: Date.now(),
    };
    store.add(entry);
    await new Promise<void>((resolve, reject) => {
      tx.oncomplete = () => resolve();
      tx.onerror = () => reject(tx.error);
    });
  } catch {
    // IndexedDB not available — answers will be lost if server is unreachable
    console.warn("IndexedDB unavailable for offline save queue");
  }
}

export async function syncOfflineQueue(): Promise<number> {
  let synced = 0;
  try {
    const db = await openDB();
    const tx = db.transaction(STORE_NAME, "readonly");
    const store = tx.objectStore(STORE_NAME);
    const allRequest = store.getAll();

    const entries = await new Promise<PendingSave[]>((resolve, reject) => {
      allRequest.onsuccess = () => resolve(allRequest.result);
      allRequest.onerror = () => reject(allRequest.error);
    });

    for (const entry of entries) {
      try {
        const res = await fetch(`/api/matters/${entry.matterId}/answers`, {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            answers: entry.answers,
            currentScreenId: entry.currentScreenId,
          }),
        });

        if (res.ok) {
          // Remove synced entry
          const deleteTx = db.transaction(STORE_NAME, "readwrite");
          deleteTx.objectStore(STORE_NAME).delete(entry.id!);
          await new Promise<void>((resolve) => {
            deleteTx.oncomplete = () => resolve();
          });
          synced++;
        }
      } catch {
        // Server still unreachable, keep entry in queue
        break;
      }
    }
  } catch {
    // IndexedDB issue — nothing to sync
  }
  return synced;
}

export async function clearOfflineQueue(matterId: string): Promise<void> {
  try {
    const db = await openDB();
    const tx = db.transaction(STORE_NAME, "readwrite");
    const store = tx.objectStore(STORE_NAME);
    const allRequest = store.getAll();

    const entries = await new Promise<PendingSave[]>((resolve, reject) => {
      allRequest.onsuccess = () => resolve(allRequest.result);
      allRequest.onerror = () => reject(allRequest.error);
    });

    const deleteTx = db.transaction(STORE_NAME, "readwrite");
    const deleteStore = deleteTx.objectStore(STORE_NAME);
    for (const entry of entries) {
      if (entry.matterId === matterId && entry.id) {
        deleteStore.delete(entry.id);
      }
    }
    await new Promise<void>((resolve) => {
      deleteTx.oncomplete = () => resolve();
    });
  } catch {
    // Ignore cleanup errors
  }
}
