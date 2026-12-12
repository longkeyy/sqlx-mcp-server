import { test } from "node:test";
import assert from "node:assert/strict";
import { focusIsVisible } from "./focusVisible.mjs";

// An element that answers matches() the way a browser would.
const element = (matches) => ({ matches });

test("focus is visible when the browser says it is", () => {
  assert.equal(focusIsVisible(element(() => true)), true);
});

test("focus is not visible when the browser says it is not", () => {
  assert.equal(focusIsVisible(element(() => false)), false);
});

test("it asks about :focus-visible and nothing else", () => {
  const asked = [];
  focusIsVisible(
    element((selector) => {
      asked.push(selector);
      return true;
    }),
  );
  assert.deepEqual(asked, [":focus-visible"]);
});

// A browser from before :focus-visible rejects the selector instead of
// answering. The keyboard user must still see the name of the button, so the
// answer is yes, and the focus handler that asked goes on to its next line.
test("a browser that rejects the selector gets the benefit of the doubt", () => {
  const rejects = element((selector) => {
    throw new SyntaxError(`'${selector}' is not a valid selector`);
  });
  assert.equal(focusIsVisible(rejects), true);
});
