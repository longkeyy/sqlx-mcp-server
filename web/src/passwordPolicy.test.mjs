import test from "node:test";
import assert from "node:assert/strict";
import {
  MAX_PASSWORD_LENGTH,
  MIN_PASSWORD_LENGTH,
  confirmProblem,
  isWellFormed,
  passwordLength,
  passwordProblem,
} from "./passwordPolicy.mjs";

// The server counts a password in code points, the way Go counts runes, and
// takes it as typed. These rules mirror its own, so that the form can say what
// is wrong before anything is sent; the server still has the last word.

test("the limits are those of the server", () => {
  assert.equal(MIN_PASSWORD_LENGTH, 10);
  assert.equal(MAX_PASSWORD_LENGTH, 256);
});

test("a password is counted in characters, not in UTF-16 units", () => {
  assert.equal(passwordLength(""), 0);
  assert.equal(passwordLength("abc"), 3);
  // One character, two UTF-16 units.
  assert.equal("\u{1f600}".length, 2);
  assert.equal(passwordLength("\u{1f600}"), 1);
  assert.equal(passwordLength("\u5bc6\u7801\u5bc6\u7801"), 4);
  // Not normalized: a letter and its accent are two characters, as the server
  // counts them.
  assert.equal(passwordLength("e\u0301"), 2);
  assert.equal(passwordLength("\u00e9"), 1);
});

test("ten to 256 characters are accepted, whatever they are", () => {
  for (const password of [
    "a".repeat(10),
    "a".repeat(256),
    "\u{1f600}".repeat(10),
    "\u{1f600}".repeat(256),
    "\u5bc6\u7801".repeat(5),
    // Blanks are characters too: nothing is trimmed.
    " ".repeat(10),
    " abcdefghi",
    "abcdefghi ",
    "tab\tinside-12",
  ])
    assert.equal(passwordProblem(password), "", JSON.stringify(password));
});

test("a password that is too short or too long says which limit it breaks", () => {
  assert.match(passwordProblem(""), /10/);
  assert.match(passwordProblem("a".repeat(9)), /10/);
  assert.match(passwordProblem("\u{1f600}".repeat(9)), /10/);
  assert.match(passwordProblem("a".repeat(257)), /256/);
  assert.match(passwordProblem("\u{1f600}".repeat(257)), /256/);
});

// Written out as JSON, a lone surrogate becomes an escape that the server reads
// as another character, so the password it checks would not be the one typed.
test("a lone surrogate is refused", () => {
  assert.equal(isWellFormed("plain"), true);
  assert.equal(isWellFormed("\u{1f600}"), true);
  assert.equal(isWellFormed("\ud83d"), false);
  assert.equal(isWellFormed("\ude00"), false);
  assert.equal(isWellFormed("a\ud83dz"), false);
  // Reversed, a pair is two lone halves.
  assert.equal(isWellFormed("\ude00\ud83d"), false);
  assert.match(passwordProblem("a".repeat(12) + "\ud83d"), /character/i);
});

test("a message never repeats the password", () => {
  const typed = "secret-" + "\ud83d";
  assert.doesNotMatch(passwordProblem(typed), /secret/);
  assert.doesNotMatch(passwordProblem("short"), /short/);
});

test("the confirmation has to be the same text", () => {
  assert.equal(confirmProblem("correct horse", "correct horse"), "");
  assert.equal(confirmProblem("", ""), "");
  for (const [password, confirmation] of [
    ["correct horse", "correct horsE"],
    ["correct horse", "correct horse "],
    ["correct horse", " correct horse"],
    ["correct horse", ""],
    ["\u00e9clair-1234", "e\u0301clair-1234"],
  ])
    assert.match(
      confirmProblem(password, confirmation),
      /same/i,
      JSON.stringify([password, confirmation]),
    );
});
