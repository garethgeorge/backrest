export const SEALED_SECRET_PREFIX = "backrest:sealed:v1:";

export function isSealedSecret(value: unknown): value is string {
  return typeof value === "string" && value.startsWith(SEALED_SECRET_PREFIX);
}
