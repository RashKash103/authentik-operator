# 5. Observe before manage

**Status:** Accepted

## Context

An authentik set up by hand can only be brought under the operator by
adopting its objects. Adoption with `Manage` writes on the first reconcile.
Any difference between the manifest and authentik is applied at once, and a
mistake in the manifest becomes an outage. A person importing an installation
needs to see what the operator would change before it changes anything.

## Decision

Every managed kind gets `spec.managementPolicy`, `Manage` (the default) or
`Observe`.

- **Observe is enforced in the engine, not in each kind.** The shared sync
  has a single place where an existing object is written. Under `Observe` that
  place asks the kind's adapter for drift instead, and the create path refuses
  to create. A kind whose adapter cannot report drift fails with
  `InvalidSpec` rather than falling back to writing. Every adapter is required
  to implement it at compile time.
- **Drift is computed from the request `Manage` would send.** The adapter
  builds the same request and compares it with what it read. Comparing
  against the spec by a separate mapping would need a second mapping per kind
  to keep in step, and would report something other than what the switch to
  `Manage` does.
- **Only fields the request carries are compared.** A field the spec leaves
  out is not sent (see
  [Ownership](../guides/ownership.md#fields-the-manifest-leaves-out-are-left-alone)),
  so it cannot drift.
  Lists of plain values compare as sets, because authentik does not promise
  an order. Nested objects compare key by key.
- **Observe needs no adoption policy, and always orphans.** Reading takes
  nothing over. An object the resource never wrote is not the resource's to
  delete, including one it created under `Manage` before being switched.
- **Drift makes `Ready` false, but not `Synced`.** The API was reached. A
  resource that does not match its spec is not ready, and a `kubectl wait`
  on `Ready` must not pass over drift.
- **Observed resources are compared every five minutes.** Nothing else would
  notice a change made in authentik, because an observed resource is never
  written, and so never re-read as a side effect.

An export command writes resources in `Observe` from a live instance, so an
import starts from what authentik has rather than from a hand-written
manifest.

## Consequences

- Switching a resource from `Observe` to `Manage` applies exactly the listed
  drift, which is what makes the switch reviewable.
- A `managementPolicy` dropped by an older CRD silently means `Manage`. The
  upgrade notes and the import guide say to check the CRD first.
- Rotating an OAuth2 client secret writes to authentik, so it is refused
  under `Observe`.
