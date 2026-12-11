# Ownership and deletion

authentik has no tagging system. There is no label, annotation or owner field on
a provider that could say "this one belongs to that operator", so the question
of which objects an operator may delete has to be answered somewhere else.

This page is where that answer is written down.

## The record lives on the custom resource

When the operator creates or adopts an authentik object it records authentik's
own identifier in `status.remoteID`:

```mermaid
flowchart LR
  CR["OAuth2Provider/grafana<br/><i>status.remoteID: 7</i>"]
  AK["authentik provider<br/><i>pk 7</i>"]
  CR -- creates --> AK
  AK -. "id recorded on status" .-> CR
```

Everything downstream keys off that value:

| Question | Answered by |
| --- | --- |
| Which authentik object is this resource's? | `status.remoteID` |
| Did this operator create it? | `status.remoteID` equals the ID found by name |
| What does deleting this resource delete? | Exactly `status.remoteID`, never "the object with this name" |

`status.remoteID` holds whatever authentik uses to address that kind: a numeric
primary key for providers, the slug for an application, a UUID for everything
else.

!!! note "There is no local state, and there should not be"

    The operator writes no state to disk and needs no volume. The record already
    lives in etcd, replicated and backed up with the cluster, and scoped to the
    lifetime of the resource that owns it.

    A local cache would add a second source of truth that can disagree with the
    first after a restore or a re-apply, and an `ReadWriteOnce` volume would pin
    the operator to one node and one replica — which is exactly what leader
    election exists to avoid.

## Fields the manifest leaves out are left alone

The operator owns the fields a manifest sets, and only those. A field left out
keeps whatever value it has in authentik, whether an administrator set it in the
UI or authentik chose it when the object was created. That is what makes
adopting an existing configuration safe: a manifest can start with only the
required fields and grow one field at a time.

This holds for every kind, including the fields authentik requires on every
update or replaces whole:

| Kind | Left out of the manifest | Effect in authentik |
| --- | --- | --- |
| Application | `providerRef`, `backchannelProviderRefs` | Attached providers stay attached |
| OAuth2Provider | `redirectURIs` | The existing redirect URIs are kept |
| Outpost | `config`, or some of its keys | Undeclared keys are kept; declared keys are applied over them |
| Outpost | `serviceConnectionRef` | The existing service connection stays |
| Service connections | `local`, TLS key pairs, `url` | Kept as they are |

No field has a schema default that is sent to authentik, so nothing changes
behind a manifest's back. Required fields, such as a proxy provider's `mode`,
have no default either: the manifest has to say what it means.

!!! note "Removing a field from a manifest does not clear it"

    Because an omitted field is left alone, deleting a line from a manifest
    stops the operator managing that field but does not reset it in authentik.
    To change a value, set the new one. To clear a reference such as an
    application's provider, do it in authentik after removing it from the
    manifest.

## Deletion deletes an ID, not a name

```go
if status.RemoteID == "" {
    return true, nil          // nothing was ever created
}
err := req.Adapter.Delete(ctx, status.RemoteID)
```

Two consequences worth knowing:

- **Renaming is safe.** An object renamed on either side is still found, because
  the ID did not change.
- **A resource that never reconciled deletes nothing.** An empty `remoteID`
  means no authentik object was created, so the finalizer is released
  immediately rather than guessing at a name.

## What deletion does by default

`deletionPolicy` decides whether deleting the resource also deletes the
authentik object. Left unset, the answer depends on how the resource got the
object:

| How the object was acquired | `deletionPolicy` unset | `Delete` | `Orphan` |
| --- | --- | --- | --- |
| Created by this resource | Deleted | Deleted | Kept |
| Adopted (`status.adopted: true`) | **Kept** | Deleted | Kept |
| Observed (`managementPolicy: Observe`) | Kept | Kept | Kept |

An adopted object existed before the resource did, so removing the manifest
leaves it where it was. An observed one was never written by the resource at
all; see [Importing an existing installation](importing.md). `status.effectiveDeletionPolicy` shows which policy
applies to each resource.

`status.adopted` is set once and never cleared. An adopted object that is later
deleted in authentik and recreated by the operator is still treated as adopted,
because the safer mistake is to keep an object rather than delete it.

!!! danger "GitOps pruning deletes resources"

    With Flux `prune: true`, or Argo CD with pruning on, removing or renaming a
    manifest deletes its custom resource. Under `Delete` that deletes the
    authentik object too.

    For an application, that also removes its policy bindings, which the
    operator does not manage. If the manifest is then restored, the application
    is recreated **with no bindings, and an application with no bindings is open
    to every authenticated user**. Leave `deletionPolicy` unset on adopted
    objects, or set `Orphan`, unless you have decided removal should really
    delete them.

## Several operators, one authentik

Each operator install has its own etcd, its own custom resources, and its own
`remoteID` values. Deleting by ID is what keeps them apart: operator A removes
provider `7` and cannot touch operator B's provider `9`, whatever either is
called.

Names are the half that needs help, which is what
[`connection.spec.cluster`](connections.md#several-operators-one-authentik)
provides. Without it both operators compute the same name, and whichever
reconciles second finds the other's object by name and either refuses it as a
conflict or adopts it.

```mermaid
flowchart TB
  subgraph EU["cluster prod-eu"]
    A["OAuth2Provider/grafana<br/><i>remoteID 7</i>"]
  end
  subgraph US["cluster prod-us"]
    B["OAuth2Provider/grafana<br/><i>remoteID 9</i>"]
  end
  A --> P1["grafana-prod-eu"]
  B --> P2["grafana-prod-us"]
```

Outpost membership works the same way and is described under
[Outposts](outposts.md#membership-is-declared-on-the-provider): the operator
records the providers it attached in `status.managedProviderIDs` and detaches
only from that set, so a provider attached by another operator instance or by
hand survives.

## When the record is lost

If `status.remoteID` is lost while the resource remains — a partial restore, or
someone stripping status — the next reconcile finds the object by name and sees
that the recorded ID does not match. It then applies `adoptionPolicy`:

`FailOnConflict` (the default)

:   Refuses, with `AdoptionConflict` naming the object it found. Nothing is
    changed. This is deliberate: an operator that silently took over whatever
    shared its name would be indistinguishable from one that had quietly
    adopted another team's provider.

`AdoptExisting`

:   Takes ownership and records the ID. Use it once you have confirmed the
    object really is the one this resource should manage.

See [ADR 0002](../decisions/0002-adoption-policy.md) for why the default is the
strict one.

!!! warning "Adoption cannot tell another operator's object from a stray one"

    Nothing is written into authentik to say which operator manages an object;
    `status.remoteID` on the custom resource is the only record. So
    `AdoptExisting` will take over an object that another operator installation
    manages, if it can find it by name.

    `spec.cluster` on the connection prevents that for providers, outposts and
    service connections, by giving each installation different names. It cannot
    for applications, whose slugs are never scoped. The operator emits a
    `Warning` event whenever it adopts without that separation:

    | Event reason | When |
    | --- | --- |
    | `AdoptedWithoutClusterIdentity` | Adopted through a connection with no `spec.cluster` |
    | `AdoptedUnscopedName` | Adopted an application, whatever the connection says |

    With a single operator per authentik, these are expected and harmless.
    With several, treat them as a takeover to investigate. See
    [ADR 0003](../decisions/0003-ownership-without-markers.md).

## What is not covered

!!! warning "A resource removed while the operator is down leaks its object"

    Deleting a custom resource while the operator is not running — or forcing it
    past its finalizer with `--grace-period=0`, or deleting the namespace with
    the operator offline — leaves the authentik object in place with nothing
    recording that it existed.

    No amount of operator-side bookkeeping fixes this. The resource is gone, so
    nothing expresses that a deletion was ever intended; acting on a leftover
    local record would mean deleting authentik objects with no live owner, which
    is a worse failure than leaking one.

    The finalizer is what normally prevents it: deletion of the resource blocks
    until the authentik object is gone. Set `deletionPolicy: Orphan` for
    anything you would rather leak than lose.

## See also

- [Connections](connections.md#several-operators-one-authentik) — cluster identity.
- [Outposts](outposts.md#membership-is-declared-on-the-provider) — additive membership.
- [ADR 0002 — Adoption policy](../decisions/0002-adoption-policy.md).
- [Conditions](../reference/conditions.md) — `AdoptionConflict` and the rest.
