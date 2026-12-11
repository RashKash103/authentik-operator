# 0003 — Ownership is recorded on the custom resource, not in authentik

- **Status:** Accepted
- **Date:** 2026-12-11
- **Deciders:** Project owner
- **Supersedes:** [ADR 0002](0002-adoption-policy.md), supporting rules 1–3
- **Superseded by:** —

## Context

[ADR 0002](0002-adoption-policy.md) chose `FailOnConflict` as the default
adoption policy, and that decision stands. Its supporting rules 1–3 went
further. They said the operator would write a provenance marker into every
authentik object it created or adopted, naming the managing installation and
the source custom resource, and would use that marker to:

1. tell its own objects from anyone else's by a positive check rather than a
   name match;
2. recognise its own work and update it whatever `adoptionPolicy` says;
3. refuse, even under `AdoptExisting`, an object whose marker names a different
   installation.

None of that was built, and the operator does not behave that way. The rules
describe a safety property, "two installations cannot take over each other's
objects", that nothing enforces. A reader of ADR 0002 would believe
`AdoptExisting` is safe between installations. It is not.

The marker was not built because authentik offers nowhere to put it:

- Providers, service connections and the provider half of every object kind
  have no attributes, labels or free-text field.
- Applications have `meta_description` and similar, but those are shown to
  every user who can see the application. Writing operator metadata there
  publishes it, and a human editing the description deletes it.
- Outposts have `config`, which authentik interprets. Unknown keys are kept
  today, but nothing guarantees that.

A marker that exists on some kinds, sits in a user-visible field on others and
is missing from the rest cannot be the basis of a safety rule. Rule 1 also
admitted the problem: a person clearing the field turns case 1 into case 3.

## Decision

**Ownership is established by two things the operator controls, and no
marker is written to authentik.**

1. **`status.remoteID` on the custom resource is the ownership record.** The
   operator manages exactly the authentik object whose ID it recorded when it
   created or adopted it. Lookup by ID beats lookup by name, so renames on
   either side do not create duplicates. Deletion acts on the recorded ID only,
   so it cannot remove an object this resource never owned.

2. **`spec.cluster` on the connection keeps installations apart by name.** Each
   installation that shares an authentik sets its own cluster identity. The
   operator appends it to the names of providers, outposts and service
   connections, so two installations look up, create, adopt and delete
   different objects. Without it they share one namespace of names.

3. **Applications are the exception, and stay one.** An application's slug is
   part of the login URL and its name is visible to every user, so neither is
   scoped. Two installations declaring the same slug are describing the same
   URL. That is a real conflict, settled by `FailOnConflict`. Picking distinct
   slugs is a decision about what users see, not something the operator can
   paper over.

4. **Adopting without that separation is reported, not refused.** When the
   operator adopts an object, it emits a `Warning` event if nothing separated
   the lookup from another installation's objects:

   - `AdoptedWithoutClusterIdentity` when the connection has no `spec.cluster`;
   - `AdoptedUnscopedName` for an application, whatever the connection says.

   A single installation with no cluster identity is the common and correct
   setup, so making `spec.cluster` mandatory for `AdoptExisting` would punish
   the normal case to protect the rare one. The warning makes the takeover
   visible where an administrator looks (`kubectl describe`, event alerts).

Rule 4 of ADR 0002 (the policy governs acquisition, not release) and rule 5
(the conflict message must be actionable) are unaffected.

## Consequences

### Positive

- The documentation now matches the code. No safety claim rests on an
  unimplemented mechanism.
- Nothing operator-internal appears in authentik, so nothing in authentik's UI
  can be edited to break ownership.
- No extra read or write per reconcile.

### Negative

- **Two installations sharing an authentik without distinct `spec.cluster`
  values can still adopt each other's objects** when either sets
  `AdoptExisting`. The warning event says so; it does not stop it.
- **Ownership lives in etcd.** If `status.remoteID` is lost (a restore without
  status, or a resource recreated from a manifest), the object is found by
  name again and is subject to `adoptionPolicy`, as ADR 0002 already
  described. There is no record in authentik to recover from.
- Applications have no protection between installations beyond
  `FailOnConflict`. Setting `AdoptExisting` on an application is a claim that
  no other installation manages that slug.

## Alternatives considered

- **Write a marker wherever a field exists, and nowhere else.** Rejected:
  protection that varies by kind is harder to reason about than none, and
  the kinds with the most sensitive configuration (providers) are the ones with
  nowhere to put it.
- **Require `spec.cluster` whenever `AdoptExisting` is set.** Rejected for the
  reason in decision 4: it penalises the single-installation case, which is
  most installations, and does nothing for applications.
- **Keep a registry of owned IDs in a ConfigMap or a custom resource.** Rejected:
  it is a second copy of `status.remoteID` with the same failure modes. It is
  also not visible to another installation, which is the case the marker was
  meant for.

## References

- [Ownership and deletion](../guides/ownership.md): the user-facing account of
  these rules.
- [Connections: several operators, one authentik](../guides/connections.md#several-operators-one-authentik):
  how `spec.cluster` scopes names.
