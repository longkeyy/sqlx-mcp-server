import test from "node:test";
import assert from "node:assert/strict";
import { addressIds, scopeRequest, scopeTags } from "./tokenScope.mjs";

test("a token for every instance sends no instance list", () => {
  assert.deepEqual(scopeRequest({ all: true, ids: ["app"] }), {});
});

test("a token for chosen instances sends them once each", () => {
  assert.deepEqual(
    scopeRequest({ all: false, ids: ["app", "reporting", "app"] }),
    {
      instances: ["app", "reporting"],
    },
  );
});

test("a token for chosen instances needs at least one", () => {
  for (const ids of [[], undefined]) {
    assert.throws(
      () => scopeRequest({ all: false, ids }),
      /at least one instance/,
    );
  }
});

test("a token for every instance has addresses for every listed instance", () => {
  const token = { all_instances: true, instances: [] };
  assert.deepEqual(addressIds(token, ["app", "reporting"]), [
    "app",
    "reporting",
  ]);
  // The API always says; a reply without the field means every instance, as
  // a request without instances does.
  assert.deepEqual(addressIds({}, ["app"]), ["app"]);
});

test("a token for chosen instances has addresses for those alone", () => {
  const token = { all_instances: false, instances: ["reporting"] };
  assert.deepEqual(addressIds(token, ["app", "reporting"]), ["reporting"]);
  assert.deepEqual(
    addressIds({ all_instances: false, instances: [] }, ["app"]),
    [],
  );
  assert.deepEqual(addressIds({ all_instances: false }, ["app"]), []);
});

test("the token list shows what each token reaches", () => {
  assert.deepEqual(scopeTags({ all_instances: true, instances: [] }), [
    { kind: "all", label: "All instances", warning: false },
  ]);
  assert.deepEqual(
    scopeTags({ all_instances: false, instances: ["app", "reporting"] }),
    [
      { kind: "instance", label: "app", warning: false },
      { kind: "instance", label: "reporting", warning: false },
    ],
  );
  // Deleting the last of its instances leaves a token reaching none.
  assert.deepEqual(scopeTags({ all_instances: false, instances: [] }), [
    { kind: "none", label: "No instances", warning: true },
  ]);
});

test("a tag's kind does not depend on its words", () => {
  // An instance may carry any ID, even one that reads like another tag.
  const [tag] = scopeTags({ all_instances: false, instances: ["All instances"] });
  assert.equal(tag.kind, "instance");
});
