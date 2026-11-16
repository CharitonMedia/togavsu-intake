/**
 * Client-side encryption for sensitive fields (SSN).
 * Uses AES-256-GCM via Web Crypto API.
 *
 * The encryption key is derived from the matter ID + a server-provided salt.
 * This provides at-rest encryption in IndexedDB and in transit to the server,
 * where the server holds the decryption context.
 */

const ALGORITHM = "AES-GCM";
const KEY_LENGTH = 256;

async function deriveKey(matterId: string, salt: string): Promise<CryptoKey> {
  const encoder = new TextEncoder();
  const keyMaterial = await crypto.subtle.importKey(
    "raw",
    encoder.encode(matterId + salt),
    "PBKDF2",
    false,
    ["deriveKey"],
  );

  return crypto.subtle.deriveKey(
    {
      name: "PBKDF2",
      salt: encoder.encode(salt),
      iterations: 100000,
      hash: "SHA-256",
    },
    keyMaterial,
    { name: ALGORITHM, length: KEY_LENGTH },
    false,
    ["encrypt", "decrypt"],
  );
}

export async function encryptField(
  value: string,
  matterId: string,
  salt: string,
): Promise<string> {
  const key = await deriveKey(matterId, salt);
  const encoder = new TextEncoder();
  const iv = crypto.getRandomValues(new Uint8Array(12));

  const encrypted = await crypto.subtle.encrypt(
    { name: ALGORITHM, iv },
    key,
    encoder.encode(value),
  );

  // Encode as base64: iv + ciphertext
  const combined = new Uint8Array(iv.length + new Uint8Array(encrypted).length);
  combined.set(iv);
  combined.set(new Uint8Array(encrypted), iv.length);

  return btoa(String.fromCharCode(...combined));
}

export async function decryptField(
  encoded: string,
  matterId: string,
  salt: string,
): Promise<string> {
  const key = await deriveKey(matterId, salt);
  const combined = new Uint8Array(
    atob(encoded)
      .split("")
      .map((c) => c.charCodeAt(0)),
  );

  const iv = combined.slice(0, 12);
  const ciphertext = combined.slice(12);

  const decrypted = await crypto.subtle.decrypt(
    { name: ALGORITHM, iv },
    key,
    ciphertext,
  );

  return new TextDecoder().decode(decrypted);
}
