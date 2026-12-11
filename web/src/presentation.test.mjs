import test from "node:test";
import assert from "node:assert/strict";
import { statusView } from "./presentation.mjs";

test("a test just run decides the state", () => {
  assert.deepEqual(statusView({ status: "unknown" }, { ok: true }), {
    kind: "ok",
    label: "Connected",
  });
  assert.deepEqual(
    statusView({ status: "unknown" }, { ok: false, error: "refused" }),
    { kind: "error", label: "refused" },
  );
});

test("a test just run beats the stored state", () => {
  assert.equal(statusView({ status: "unavailable" }, { ok: true }).kind, "ok");
  assert.equal(
    statusView({ status: "available" }, { ok: false, error: "x" }).kind,
    "error",
  );
});

test("a failed test without a message still says it failed", () => {
  for (const tested of [{ ok: false }, { ok: false, error: "" }]) {
    assert.deepEqual(statusView({}, tested), {
      kind: "error",
      label: "Connection failed",
    });
  }
});

test("without a test the stored state decides", () => {
  assert.deepEqual(statusView({ status: "available" }), {
    kind: "ok",
    label: "Available",
  });
  assert.deepEqual(statusView({ status: "unavailable" }), {
    kind: "error",
    label: "Unavailable",
  });
});

test("an untested instance says so instead of showing the raw status", () => {
  for (const instance of [
    { status: "unknown" },
    { status: "" },
    {},
    { status: "something else" },
    undefined,
  ]) {
    assert.deepEqual(statusView(instance), {
      kind: "unknown",
      label: "Not tested",
    });
  }
});
