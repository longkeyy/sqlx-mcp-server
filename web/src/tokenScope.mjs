// The instances an MCP token reaches. A token reaches every instance,
// including ones added later, or the instances it lists. Deleting an instance
// takes it out of every list, so a token whose instances were all deleted
// reaches none; an instance created later under the same ID is not one of
// them.

// scopeRequest returns the fields of POST /api/tokens that set what the new
// token reaches: none for every instance, or the chosen instance IDs.
export function scopeRequest({ all, ids }) {
  if (all) return {};
  const instances = [...new Set(ids ?? [])];
  if (instances.length === 0) {
    throw new Error(
      "Choose at least one instance, or let the token reach every instance",
    );
  }
  return { instances };
}

// addressIds returns the IDs of the listed instances to show addresses for:
// every one for a token that reaches every instance, else the token's own.
// The API says which with all_instances; a reply without it means every
// instance, as a request without instances does.
export function addressIds(token, listedIds) {
  if (token.all_instances === false) return [...(token.instances ?? [])];
  return [...listedIds];
}

// scopeTags describes what a token reaches, as the tags of its row. kind says
// which sort of tag it is ("all", "none" or "instance"), so the page need not
// guess it from the words, which for an instance are its ID.
export function scopeTags(token) {
  if (token.all_instances !== false)
    return [{ kind: "all", label: "All instances", warning: false }];
  const ids = token.instances ?? [];
  if (ids.length === 0)
    return [{ kind: "none", label: "No instances", warning: true }];
  return ids.map((id) => ({ kind: "instance", label: id, warning: false }));
}
