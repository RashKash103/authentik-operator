# Importing an existing installation

An authentik that was set up by hand can be brought under the operator
without the operator writing anything until you have reviewed what it would
change. There are three steps:

1. Export the installation as resources in `Observe`.
2. Apply them, and read what each reports.
3. Switch them to `Manage`, one at a time.

## `managementPolicy`

Every managed kind has `spec.managementPolicy`:

| Value | Writes to authentik | Creates a missing object | On deletion of the resource |
| --- | --- | --- | --- |
| `Manage` (default) | Yes, to match the spec | Yes | Per `deletionPolicy` |
| `Observe` | **Never** | No: reports `ObservedObjectMissing` | Always left in place |

An observed resource finds its object by the same name or slug a managed one
would, and records its ID in `status.remoteID`. It needs no
`adoptionPolicy`, because it takes nothing over. It then compares the object
with the spec and reports the result in the
[`DriftDetected` condition](../reference/conditions.md#driftdetected):

```console
$ kubectl get application example-app -o jsonpath='{.status.conditions[?(@.type=="DriftDetected")].message}'
1 field differs from the spec (authentik field names): meta_launch_url: spec "https://app.example.com", authentik "https://old.example.com"
```

The comparison uses the same request `Manage` would send, so the list is
exactly what switching to `Manage` would change. Only fields the spec sets
are compared, and secret values are never shown.

## 1. Export

The `export` command reads authentik and writes the resources that describe
it. It only reads, and any token that can view the objects will do.

```sh
export AUTHENTIK_TOKEN=...   # or -token-file
go run ./cmd/export \
  -url https://authentik.example.com \
  -namespace authentik-import \
  -connection authentik \
  -output import.yaml
```

It writes:

- every application, or only those named with `-application <slug>`
  (repeatable);
- their OAuth2, proxy and SAML providers;
- the `Flow`, `PropertyMapping` and `CertificateKeyPair` resources those
  providers reference;
- the outposts serving those providers, as references to the existing outposts
  (`existingOutpostName`, or `embedded: true`). Their deployment and
  configuration stay yours;
- the policy bindings on those applications, as `PolicyBinding` resources.

Every resource has `managementPolicy: Observe` and
`adoptionPolicy: AdoptExisting`, and no `deletionPolicy`, so an object it
adopts is [orphaned](ownership.md) on deletion even after the switch to
`Manage`.

**No secret is exported.** An OAuth2 provider's client secret stays in
authentik. Its client ID is exported, because it is not secret. A provider of
a kind the operator does not manage, such as LDAP, is referenced by name with
`existingProviderName` and left as it is.

An application with no enabled binding admits every user, so it is exported
with `access.public: true`, which is what it is today. Without that, it would
be [restricted](access.md), and switching it to `Manage` would detach its
provider. The command lists each one it finds as a note: decide whether each
should be public before going further.

Read the file before applying it. The command prints notes about anything it
could not express.

## 2. Apply and review

!!! danger "Check the CRDs know `managementPolicy` first"

    With CRDs older than the operator, the API server silently drops the field,
    and the resources are **managed**. See [Upgrading](../operations/upgrading.md).

    ```sh
    kubectl explain application.spec.managementPolicy
    ```

```sh
kubectl create namespace authentik-import
kubectl apply -n authentik-import -f connection.yaml   # the AuthentikConnection and its token Secret
kubectl apply -f import.yaml
```

Then list what differs:

```sh
kubectl get applications,oauth2providers,proxyproviders,samlproviders,outposts,policybindings \
  -n authentik-import \
  -o custom-columns='KIND:.kind,NAME:.metadata.name,DRIFT:.status.conditions[?(@.type=="DriftDetected")].status'
```

On an installation nobody has touched since the export, every row says
`False`. Each `True` lists its fields in the condition's message. For each
one, either change the spec to what authentik has, or accept that `Manage`
will apply the spec.

## 3. Switch to Manage

Switch one resource at a time, starting with the least important:

```sh
kubectl patch application example-app -n authentik-import --type=merge \
  -p '{"spec":{"managementPolicy":"Manage"}}'
```

The operator applies the spec, which changes exactly the fields
`DriftDetected` listed, and removes the condition. From then on it corrects
any change made in authentik.

Switching back to `Observe` is always safe: it stops all writes at once.

## With Flux

Keep the import in its own Flux `Kustomization`, so that it can be suspended
without touching anything else, and commit the export as it is: in `Observe`.
The switch to `Manage` is then a reviewed commit per resource. Set `prune` on
the `Kustomization` only once you are sure: an observed resource is never
deleted from authentik, but a managed one follows its `deletionPolicy`.

```yaml title="clusters/example/authentik-import.yaml"
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: authentik-import
  namespace: flux-system
spec:
  dependsOn:
    - name: authentik-operator   # the operator, and so its CRDs, first
  interval: 10m
  path: ./authentik/import
  prune: false
  sourceRef:
    kind: GitRepository
    name: flux-system
```

See [GitOps with Flux](gitops-flux.md) for installing the operator.
