# 0004 — Applications are restricted until bound, and bindings are their own kind

- **Status:** Accepted
- **Date:** 2026-12-11
- **Deciders:** Project owner
- **Supersedes:** —
- **Superseded by:** —

## Context

In authentik, who may use an application is decided by its **bindings**: the
groups, users and policies attached to it. An application with **no bindings
admits every user**. That default is reasonable for authentik's UI, where an
administrator creates the application and binds it in the same sitting. It is
dangerous for an operator, for three reasons:

1. **The operator could not express bindings at all.** Access control, usually
   the most important property of an application, stayed in the UI, split from
   the declared state, with nothing in the cluster saying it existed.
2. **Access was lost silently on recreate.** authentik deletes an
   application's bindings when it deletes the application. A resource deleted
   and reapplied came back with no bindings, which means open to everyone, and
   reported `Ready`.
3. **Creation opened a window.** Even with bindings declared, an application is
   created before anything can be bound to it: a binding needs the
   application's ID. Between the two, the application admits everyone.

## Decision

### Bindings are a separate kind

A namespaced `PolicyBinding` attaches exactly one **subject** (an existing
group, user or policy) to one **target** (an application, named by its
`Application` resource or by the slug of an existing application).

- **Groups, users and policies are referenced, never created or changed.**
  Managing them is still out of scope.
- **A binding's identity is its target and subject.** authentik bindings have
  no name, so adoption matches on that pair. More than one binding on the
  target with the same subject is ambiguous, reported as `ReferenceAmbiguous`
  and never resolved by picking one.
- **Bindings are additive.** Each resource manages exactly the binding whose
  ID it recorded in `status.remoteID`. Bindings made by hand, or by another
  resource, are never read as drift and never removed. This is the same rule
  as outpost membership.
- **Fields left out keep authentik's value,** as for every other kind. `order`
  is required by authentik on every update, so when the spec leaves it out the
  observed value is sent back.

A separate kind rather than a list on `Application` composes better. One team
can own an application while another owns who may use it. A binding can name
an application this operator does not manage. Removing one binding is
deleting one resource, not editing a list whose other entries someone else
maintains.

### Applications are restricted unless they say otherwise

`Application.spec.access` takes exactly one of:

- **`restricted: true`, the default when unset.** The application needs at
  least one enabled binding in authentik.
- **`public: true`.** An explicit opt-in to authentik's "no bindings means
  everyone". It shows up in review.

For a restricted application:

1. **Providers are withheld until a binding exists.** A new application is
   created **without** its provider and back-channel providers. It is
   attached to them only on a reconcile that finds an enabled binding.

   An application with no provider cannot be signed in to. Measured against
   authentik 2026.11, an authorize request for an OAuth2 provider with no
   application is refused outright; once attached, it redirects to login.
   Proxy outposts serve only providers that belong to an application, and SAML
   endpoints are addressed by the application's slug. Back-channel providers
   are withheld too: an LDAP back-channel provider authenticates users
   against the same application.

2. **Bindings are counted in authentik, whoever made them.** The check is
   "does authentik hold an enabled binding for this application", not "does a
   `PolicyBinding` resource exist". authentik enforces the former. A binding
   made by hand protects an adopted application exactly as well as one from a
   resource.

3. **Attached providers are never detached.** An application that already has
   a provider and no binding, typically an adopted one, is already open.
   Detaching its provider would be an outage decided by a reconcile. The
   operator reports it instead.

4. **`Ready` reports access.** `Synced` stays `True`, because the sync
   succeeded. `Ready` is `False` until a binding exists, with one of two
   reasons:

   - `AccessPending`: no binding, providers withheld. Nobody can use the
     application yet.
   - `AccessUnrestricted`: no binding, but a provider is attached. Everybody
     can use the application.

   Both requeue, and a `PolicyBinding` targeting the application enqueues it
   immediately.

### Alternatives considered

- **Create the application with a temporary deny binding, then replace it.**
  This needs a deny policy to exist, and the operator creates no policies.
  Replacing the binding is two writes with a window between them, and a
  failure between them strands the deny binding. Withholding the provider
  needs no extra object and has no window.
- **Create the bindings in the same reconcile, right after the application.**
  That narrows the window without closing it. A process dying between the two
  writes leaves the application open indefinitely.
- **Require a `PolicyBinding` resource rather than any binding.** This would
  make every adopted application with hand-made bindings not `Ready` until
  those bindings were re-declared, and would protect nothing extra: authentik
  enforces the binding, not the resource.
- **Detach the provider of an unbound, already-open application.** Fail-closed
  in principle, but an upgrade of the operator would take down every
  application that relied on authentik's default. Reporting
  `AccessUnrestricted` leaves the decision with a person.

## Consequences

### Positive

- Access control is declarable next to the application, and reviewable.
- A new restricted application is never open to everyone, not even briefly.
  The E2E suite polls the authorize endpoint throughout creation to hold
  this.
- An application that is open by omission is visible as not `Ready`.

### Negative

- **Breaking:** an application with no bindings is no longer `Ready` unless it
  sets `access.public: true`. Existing applications are not detached, but
  alerting on `Ready` will see them.
- A restricted application with `providerRef` set shows no provider in
  `status.providerID` until it is bound. Status reports what authentik holds,
  not what was declared.
- The application controller lists the application's bindings on every
  reconcile: one extra read.
- Disabled bindings do not count. A negated or always-passing policy does: the
  operator checks that access is decided by something, not what it decides.
