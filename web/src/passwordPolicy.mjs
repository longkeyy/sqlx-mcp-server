// The rules for a new admin password, as the server states them: 10 to 256
// characters, counted as code points, taken exactly as typed. Nothing is
// trimmed and nothing is normalized, so a blank at either end, or an accent
// written as two characters, is part of the password.
//
// The forms check the rules so that a mistake is shown before anything is
// sent. The server checks them again and has the last word; it also refuses
// the access token of the MCP routes, which only it knows.

export const MIN_PASSWORD_LENGTH = 10;
export const MAX_PASSWORD_LENGTH = 256;

// passwordLength counts the characters of password the way the server does, in
// code points: an emoji is one, although it takes two UTF-16 units.
export function passwordLength(password) {
  let count = 0;
  // The iterator walks code points, not UTF-16 units.
  for (const _ of password) count++;
  return count;
}

// isWellFormed reports whether text has no lone surrogate. Written out as
// JSON, a lone surrogate becomes an escape that the server reads as another
// character, so the password it checks would not be the one typed.
export function isWellFormed(text) {
  for (let i = 0; i < text.length; i++) {
    const unit = text.charCodeAt(i);
    if (unit >= 0xd800 && unit <= 0xdbff) {
      const next = text.charCodeAt(i + 1);
      if (!(next >= 0xdc00 && next <= 0xdfff)) return false;
      i++;
    } else if (unit >= 0xdc00 && unit <= 0xdfff) {
      return false;
    }
  }
  return true;
}

// passwordProblem says what is wrong with password as a new password, or
// returns "" when nothing is. The message states the rule and never repeats
// the password.
export function passwordProblem(password) {
  if (!isWellFormed(password))
    return "The password has a character that cannot be sent. Type it again.";
  const length = passwordLength(password);
  if (length < MIN_PASSWORD_LENGTH)
    return `Use at least ${MIN_PASSWORD_LENGTH} characters.`;
  if (length > MAX_PASSWORD_LENGTH)
    return `Use at most ${MAX_PASSWORD_LENGTH} characters.`;
  return "";
}

// confirmProblem says whether the confirmation differs from the password, or
// returns "". The two have to be the same text, character for character.
export function confirmProblem(password, confirmation) {
  return password === confirmation ? "" : "The two passwords are not the same.";
}
