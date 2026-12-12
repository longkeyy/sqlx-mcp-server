import test from "node:test";
import assert from "node:assert/strict";
import { metadataName, statusView } from "./presentation.mjs";

test("metadata requests preserve literal dots, quotes and schema identity", () => {
  assert.equal(metadataName({ schema: "sales", name: "items" }), "sales.items");
  assert.equal(
    metadataName({ schema: "sales.eu", name: 'Report"Items' }),
    '"sales.eu"."Report""Items"',
  );
  assert.equal(metadataName({ name: "Report.Items" }), '"Report.Items"');
});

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

test("manual tests show pending and elapsed time without inventing a duration", () => {
  assert.deepEqual(statusView({ status: "available" }, { pending: true }), {
    kind: "unknown",
    label: "Testing…",
  });
  assert.deepEqual(statusView({}, { ok: true, latency_ms: 12 }), {
    kind: "ok",
    label: "Connected · 12 ms",
  });
  assert.equal(
    statusView({}, { ok: true, latency_ms: 0 }).label,
    "Connected · 0 ms",
  );
  for (const latency_ms of [undefined, null, -1, NaN])
    assert.equal(statusView({}, { ok: true, latency_ms }).label, "Connected");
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
