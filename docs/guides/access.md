# Access control

Who may use an application is decided in authentik by its **bindings**: the
groups, users and policies attached to it. The operator manages them with the
`PolicyBinding` kind, and refuses to leave an application open to everyone by
accident.

## Applications are restricted by default

authentik lets **every user** through an application that has no bindings. The
operator does not, unless the application says so:

```yaml
spec:
  access:
    restricted: true   # the default when access is left out
    # public: true     # every user, when nothing is bound
```

For a restricted application:

- A **new** application is created without its providers. They are attached on
  the first reconcile that finds an enabled binding, so there is no moment at
  which anyone could sign in to it unbound.
- `Ready` stays `False` until authentik holds an enabled binding for it, made
  by a `PolicyBinding` or by hand:

| `Ready` reason | Meaning | What to do |
| --- | --- | --- |
| `AccessPending` | No binding yet; providers withheld. **Nobody** can use it. | Create a `PolicyBinding`, or set `access.public: true`. |
| `AccessUnrestricted` | No binding, but a provider is already attached. **Everybody** can use it. | The same. Nothing was detached; see below. |

!!! warning "An application that is already open is reported, not closed"

    An adopted application, or one created before this check existed, may
    already have a provider and no binding. Detaching the provider would be an
    outage, so the operator leaves it attached and reports
    `AccessUnrestricted`. Bind something to it, or set `access.public: true` if
    being open is intended.

`status.enabledBindings` shows how many enabled bindings authentik held at the
last reconcile, counting all of them, whoever made them.

## Binding a group

```yaml
apiVersion: authentik.k8s.rka.sh/v1alpha1
kind: PolicyBinding
metadata:
  name: example-app-members
  namespace: my-apps
spec:
  connectionRef:
    name: default
  target:
    application:
      name: example-app        # an Application resource in this namespace
  group:
    existingName: example-group
```

The subject is exactly one of:

| Field | Grants access to |
| --- | --- |
| `group.existingName` | Members of an existing group |
| `user.existingUsername` | One existing user |
| `policy.existingName` | Whoever an existing policy admits |

Groups, users and policies are **referenced, never created or changed**. A
reference that does not resolve reports `ReferenceNotFound` and retries, so a
binding can be applied before the group it names.

To bind an application this operator does not manage, name it by slug:

```yaml
  target:
    application:
      existingSlug: example-app
```

The optional `order`, `negate`, `enabled`, `timeout` and `failureResult` fields
map to the binding's settings in authentik. Left out, they keep authentik's
value, and a new binding gets authentik's defaults.

## Bindings are additive

Each `PolicyBinding` manages exactly one binding: the one whose ID it recorded
in `status.remoteID`. Bindings made by hand, or by other resources, are not
read as drift and are never removed. Deleting a `PolicyBinding` removes only
its own binding.

How the application's bindings combine is the application's
`policyEngineMode`: `any` (one passing binding admits the user) or `all`
(every binding must pass).

## Adopting an existing binding

A binding has no name in authentik. Its identity is its **target and subject**:
a `PolicyBinding` for group `example-group` on application `example-app` finds
an existing binding of that group on that application. As with every kind,
taking it over needs `adoptionPolicy: AdoptExisting`. Left unset,
`deletionPolicy` then keeps the binding when the resource is deleted.

If the target has **several** bindings of the same subject, the match is
ambiguous. The resource reports `ReferenceAmbiguous` and changes nothing:
adopting one would leave the other deciding access unmanaged. Remove the
duplicate in authentik.

## Deleting an application deletes its bindings

authentik removes an application's bindings with it. An `Application` with the
effective deletion policy `Delete` therefore takes every binding on it with
it, including ones made by hand. To move or recover an application resource
without losing access control, delete it with `deletionPolicy: Orphan`. See
[Ownership and deletion](ownership.md#what-deletion-does-by-default).

## See also

- [ADR 0004](../decisions/0004-fail-closed-application-access.md): why
  restricted is the default and how the provider is withheld.
- [Applications](applications.md)
