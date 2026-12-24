const MIN_DIRECT_ID_LENGTH = 8;

export function directSessionId(value: string): string | null {
  const trimmed = value.trim();
  if (trimmed.length < MIN_DIRECT_ID_LENGTH || /\s/.test(trimmed)) return null;
  return trimmed;
}
