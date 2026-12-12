// How the UI shows what the API reports, kept out of the components so it can
// be tested without a browser.

// statusView describes an instance's connection state for its status icon.
// kind is "ok", "error" or "unknown"; label is the words for the icon's
// tooltip, or the failure to read beside it. tested is the reply of a
// connection test just run from this page, if any; it beats the state the
// server stored. The server's own words ("available", "unavailable",
// "unknown") are not shown as they are.
// Preserve the listed identity when an identifier contains a literal dot or
// quoting character. Ordinary identifiers remain unchanged for compatibility.
export function metadataName(object) {
  const quote = (name) => /^[A-Za-z_][A-Za-z0-9_$]*$/.test(name)
    ? name
    : '"' + name.replaceAll('"', '""') + '"';
  return [object.schema, object.name].filter((x) => x !== undefined && x !== "")
    .map(quote).join(".");
}

export function statusView(instance, tested) {
  if (tested?.pending) return { kind: "unknown", label: "Testing…" };
  if (tested) {
    const duration = Number.isFinite(tested.latency_ms) && tested.latency_ms >= 0
      ? ` · ${tested.latency_ms} ms`
      : "";
    return tested.ok
      ? { kind: "ok", label: "Connected" + duration }
      : { kind: "error", label: tested.error || "Connection failed" };
  }
  switch (instance?.status) {
    case "available":
      return { kind: "ok", label: "Available" };
    case "unavailable":
      return { kind: "error", label: "Unavailable" };
    default:
      return { kind: "unknown", label: "Not tested" };
  }
}
