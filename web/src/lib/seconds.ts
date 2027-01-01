/**
 * notSeconds says what is wrong with a number of seconds as it was typed, or
 * nothing. Number() alone would read an empty field as 0, and "1h" as no number,
 * which reaches the server as a field left out.
 */
export function notSeconds(typed: string): string | undefined {
  return /^\d+$/.test(typed.trim()) ? undefined : "This has to be a whole number of seconds, such as 3600.";
}
