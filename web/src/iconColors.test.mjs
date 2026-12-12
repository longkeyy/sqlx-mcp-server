import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

// The status icons are what says whether a connection works, which instance is
// the default and which token may write, so their colours have to stand out
// from what they sit on: WCAG 1.4.11 asks for at least 3:1 for a graphic that
// carries meaning. The words that go with them do not count, since a failure
// is read from the icon before the text.

const css = readFileSync(new URL("./style.css", import.meta.url), "utf8");

// What an icon can sit on: the white of cards, tables and dialogs, antd's
// hovered table row, and the page's own background (see style.css).
const surfaces = ["#ffffff", "#fafafa", "#f4f6fa"];
const MINIMUM = 3;

function channel(value) {
  const c = value / 255;
  return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
}

function luminance(hex) {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16));
  return 0.2126 * channel(r) + 0.7152 * channel(g) + 0.0722 * channel(b);
}

function contrast(a, b) {
  const [light, dark] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (light + 0.05) / (dark + 0.05);
}

// iconColors reads every `.icon-name { color: #rrggbb }` rule of the stylesheet.
function iconColors() {
  const found = new Map();
  for (const [, name, color] of css.matchAll(
    /\.(icon-[a-z]+)\s*\{\s*color:\s*(#[0-9a-fA-F]{6})\s*;?\s*\}/g,
  ))
    found.set(name, color.toLowerCase());
  return found;
}

test("the stylesheet colours every status icon", () => {
  assert.deepEqual(
    [...iconColors().keys()].sort(),
    ["icon-default", "icon-error", "icon-ok", "icon-unknown", "icon-writes"],
  );
});

test("every status icon keeps 3:1 against what it sits on", () => {
  const tooFaint = [];
  for (const [name, color] of iconColors())
    for (const surface of surfaces) {
      const ratio = contrast(color, surface);
      if (ratio < MINIMUM)
        tooFaint.push(`.${name} ${color} on ${surface}: ${ratio.toFixed(2)}:1`);
    }
  assert.deepEqual(tooFaint, [], `under ${MINIMUM}:1`);
});

test("the contrast calculation agrees with known values", () => {
  assert.equal(contrast("#000000", "#ffffff").toFixed(2), "21.00");
  assert.equal(contrast("#ffffff", "#ffffff").toFixed(2), "1.00");
  // The two values the stylesheet used to fail with, as measured on white.
  assert.equal(contrast("#52c41a", "#ffffff").toFixed(2), "2.27");
  assert.equal(contrast("#faad14", "#ffffff").toFixed(2), "1.90");
});
