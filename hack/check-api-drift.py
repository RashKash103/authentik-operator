#!/usr/bin/env python3
"""Report authentik API changes that would break this operator's decoding.

The operator is pinned to one authentik series because `goauthentik.io/api/v3`
is generated from one release and enforces *that* release's required properties
when decoding. A field authentik adds and marks required makes every list call
against older releases fail with `no value given for required property`. That is
how 2026.5 and 2026.2 broke: `Application.pbm_uuid` is required in 2026.8 and
absent in both.

Nothing warned about it. The E2E matrix found it by failing.

This compares authentik's published OpenAPI schema between two series and
reports only the changes that can break us, on only the schemas this operator
actually touches. Against 2026.5 -> 2026.8 that is one finding out of 925
component schemas, which is a signal worth acting on rather than a report to
skim.

It is deliberately not part of `just verify`: it needs the network, and the
verify contract has to work offline. Run it when authentik cuts a release, or
let the scheduled workflow run it.

There are two questions, and they break in different ways:

  Moving to a new series (the default). The client is regenerated, so what
  matters is whether the new client can still talk to the old release: a field
  newly required in the new spec, or a required one removed.

  Staying on a patch (--released-patches). The client is NOT regenerated, and
  authentik installs often update patches automatically. What matters is
  whether the pinned client can decode what a newer patch sends. That breaks
  on anything the pinned client requires and the server may now omit, and on a
  new enum value: the generated client rejects every enum value it does not
  know, so one added value fails every decode of that type.

Usage:
    hack/check-api-drift.py                      # pinned series vs authentik main
    hack/check-api-drift.py --candidate 2026.9   # pinned series vs a named series
    hack/check-api-drift.py --candidate 2026.11.2  # a released patch, by tag
    hack/check-api-drift.py --baseline 2026.2 --candidate 2026.8
    hack/check-api-drift.py --released-patches   # pinned client vs every patch released in its series
    hack/check-api-drift.py --pinned-client --baseline a.yml --candidate b.yml  # patch rules, any two specs
    hack/check-api-drift.py --list-schemas       # what is considered in scope

Exit codes:
    0   the schemas in scope are compatible
    1   a decode-breaking change was found
    2   the check could not run (unknown series, network failure, bad usage)
"""

from __future__ import annotations

import argparse
import pathlib
import re
import subprocess
import sys
import urllib.error
import urllib.request

import yaml

ROOT = pathlib.Path(__file__).resolve().parent.parent
VERSIONS = ROOT / "supported-versions.yaml"
CACHE = ROOT / "bin" / "schema-cache"

# authentik publishes the schema on a branch per series; `main` is the unreleased
# tip. The branch is `version-2026.8`, with a hyphen.
SCHEMA_URL = "https://raw.githubusercontent.com/goauthentik/authentik/{ref}/schema.yml"


def pinned_series() -> str:
    with VERSIONS.open() as fh:
        return str(yaml.safe_load(fh)["maximum"])


def pinned_client_release() -> str:
    """The authentik release the pinned client was generated from.

    The client's module version encodes it: v3.2026110.0 is 2026.11.0.
    """
    gomod = (ROOT / "go.mod").read_text()
    match = re.search(r"goauthentik\.io/api/v3 v3\.(\d{4})(\d{2})\d\.(\d+)", gomod)
    if not match:
        print("ERROR: cannot find the goauthentik.io/api/v3 version in go.mod", file=sys.stderr)
        sys.exit(2)
    year, minor, patch = match.groups()
    return f"{year}.{int(minor)}.{patch}"


def released_patches(series: str) -> list[str]:
    """Every final release tagged in a series, oldest first. Candidates are skipped."""
    try:
        out = subprocess.run(
            ["git", "ls-remote", "--tags", "https://github.com/goauthentik/authentik",
             f"refs/tags/version/{series}.*"],
            check=True, capture_output=True, text=True, timeout=120).stdout
    except (subprocess.SubprocessError, OSError) as exc:
        print(f"ERROR: listing authentik release tags: {exc}", file=sys.stderr)
        sys.exit(2)
    tags = set()
    for line in out.splitlines():
        ref = line.split()[-1].removesuffix("^{}")
        version = ref.removeprefix("refs/tags/version/")
        if re.fullmatch(rf"{re.escape(series)}\.\d+", version):
            tags.add(version)
    return sorted(tags, key=lambda v: int(v.rsplit(".", 1)[1]))


def git_ref(source: str) -> str:
    """The authentik git ref holding a source's schema.

    `main` is the unreleased tip; a series (2026.11) is its release branch,
    where the next patch is prepared; a release (2026.11.2) is its tag.
    """
    if source == "main":
        return "main"
    if re.fullmatch(r"\d{4}\.\d+\.\d+", source):
        return f"version/{source}"
    return f"version-{source}"


def load_spec(source: str) -> dict:
    """Load a spec by series name, release, `main`, or local path."""
    path = pathlib.Path(source)
    if path.exists():
        with path.open() as fh:
            return yaml.safe_load(fh)

    ref = git_ref(source)
    CACHE.mkdir(parents=True, exist_ok=True)
    # A release tag never changes, so its cached copy stays valid. A branch
    # moves, and is re-fetched by a fresh CI checkout anyway.
    cached = CACHE / f"{ref.replace('/', '_')}.yml"

    if not cached.exists():
        url = SCHEMA_URL.format(ref=ref)
        try:
            with urllib.request.urlopen(url, timeout=60) as resp:  # noqa: S310
                cached.write_bytes(resp.read())
        except urllib.error.HTTPError as exc:
            if exc.code == 404:
                print(f"ERROR: no schema at {url}\n"
                      f"       {source!r} is not a published authentik series or release",
                      file=sys.stderr)
                # 2, not 1: callers distinguish "the check could not run" from
                # "the check ran and found a break". Reporting a network fault
                # as a finding would file a drift issue for a typo.
                sys.exit(2)
            raise
    with cached.open() as fh:
        return yaml.safe_load(fh)


def referenced_types() -> set[str]:
    """Type names the operator mentions, from the Go source.

    Derived rather than listed, so a new adapter cannot quietly fall outside the
    check. Names that are not component schemas - the API groups, the client
    plumbing - drop out when this is intersected with the spec.
    """
    out: set[str] = set()
    for path in ROOT.rglob("*.go"):
        if "vendor" in path.parts:
            continue
        for name in re.findall(r"\bapi\.([A-Z][A-Za-z0-9]+)", path.read_text()):
            out.add(name)
            # Constructors: api.NewApplicationRequest -> ApplicationRequest.
            if name.startswith("New") and len(name) > 3 and name[3].isupper():
                out.add(name[3:])
    return out


def in_scope(spec: dict) -> set[str]:
    """Every schema the operator decodes or sends, including nested ones.

    A required property added to a *nested* schema breaks decoding exactly as
    one added to the top level does, so the root set is closed over $ref.
    """
    schemas = spec["components"]["schemas"]
    roots = {n for n in referenced_types() if n in schemas}
    # List endpoints return a paginated envelope around the model.
    roots |= {f"Paginated{n}List" for n in list(roots) if f"Paginated{n}List" in schemas}

    seen: set[str] = set()
    stack = list(roots)
    while stack:
        name = stack.pop()
        if name in seen or name not in schemas:
            continue
        seen.add(name)
        for ref in re.findall(r"#/components/schemas/([A-Za-z0-9_]+)",
                              yaml.safe_dump(schemas[name])):
            if ref not in seen:
                stack.append(ref)
    return seen


def compare_patch(pinned: dict, server: dict, names: set[str]) -> list[str]:
    """Changes in a newer patch that the pinned client cannot cope with.

    `pinned` is the spec the client was generated from; `server` is what a
    newer patch of the same series serves. The client is not regenerated, so
    the questions are whether it can decode what the server now sends, and
    whether the server still accepts what the client sends.
    """
    a = pinned["components"]["schemas"]
    b = server["components"]["schemas"]
    findings: list[str] = []

    for name in sorted(names):
        before, after = a.get(name), b.get(name)
        if before is None:
            continue
        if after is None:
            findings.append(f"{name}: schema removed in the newer patch")
            continue

        request = name.endswith("Request")
        bprops, aprops = before.get("properties", {}), after.get("properties", {})
        breq, areq = set(before.get("required", [])), set(after.get("required", []))

        if request:
            # The server rejects a request missing a field it now requires,
            # and the pinned client does not know to send it.
            for field in sorted(areq - breq):
                findings.append(
                    f"{name}.{field}: newly required - the pinned client does not send it, "
                    f"so the newer patch rejects its requests")
        else:
            # The pinned client refuses a response missing a field it requires.
            for field in sorted(breq - areq):
                why = "removed" if field not in aprops else "no longer required, so it may be omitted"
                findings.append(
                    f"{name}.{field}: {why} - the pinned client requires it in every response")

        findings += enum_findings(name, before, after, request)
        for field in sorted(set(bprops) & set(aprops)):
            findings += enum_findings(f"{name}.{field}", bprops[field], aprops[field], request)

    return findings


def enum_findings(where: str, before: dict, after: dict, request: bool) -> list[str]:
    """Enum changes the pinned client cannot cope with."""
    old, new = set(before.get("enum", []) or []), set(after.get("enum", []) or [])
    if not old and not new:
        return []
    out = []
    # A value the client may send is no longer accepted.
    if old - new:
        out.append(f"{where}: enum values removed -> {sorted(map(str, old - new))}")
    # A value the server may send is one the client rejects on decode. Enums
    # used only in requests cannot reach the client's decoder.
    if new - old and not request:
        out.append(f"{where}: enum values added -> {sorted(map(str, new - old))} - "
                   f"the pinned client rejects unknown enum values when decoding")
    return out


def compare(old: dict, new: dict, names: set[str]) -> list[str]:
    """Changes that can break decoding a response or sending a request."""
    a = old["components"]["schemas"]
    b = new["components"]["schemas"]
    findings: list[str] = []

    for name in sorted(names):
        before, after = a.get(name), b.get(name)
        if before is None:
            continue  # new schema; nothing we send or decode yet depends on it
        if after is None:
            findings.append(f"{name}: schema removed")
            continue

        bprops, aprops = before.get("properties", {}), after.get("properties", {})
        breq, areq = set(before.get("required", [])), set(after.get("required", []))

        # The pbm_uuid case: required in the newer release, so a client generated
        # from it cannot decode a response from the older one.
        for field in sorted(areq - breq):
            where = "added" if field not in bprops else "existing"
            findings.append(
                f"{name}.{field}: newly required ({where} field) - a client "
                f"generated from the newer spec cannot decode the older response")

        # A property that disappears breaks a client that still requires it.
        for field in sorted(set(bprops) - set(aprops)):
            if field in breq:
                findings.append(
                    f"{name}.{field}: removed, and the older spec requires it - "
                    f"a client generated from the older spec cannot decode the newer response")

        # Enum narrowing: a value we may still send is no longer accepted.
        for field in sorted(set(bprops) & set(aprops)):
            gone = set(bprops[field].get("enum", [])) - set(aprops[field].get("enum", []))
            if gone:
                findings.append(f"{name}.{field}: enum values removed -> {sorted(gone)}")

    return findings


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--baseline", help="series, 'main', or a path (default: the pinned series)")
    parser.add_argument("--candidate", default="main",
                        help="series, 'main', or a path (default: main)")
    parser.add_argument("--list-schemas", action="store_true",
                        help="print the in-scope schemas and exit")
    parser.add_argument("--released-patches", action="store_true",
                        help="check the pinned client against every released patch of its "
                             "series, and the series branch where the next one is prepared")
    parser.add_argument("--pinned-client", action="store_true",
                        help="judge --candidate as a newer patch served to a client generated "
                             "from --baseline, rather than as a series to regenerate for")
    args = parser.parse_args()

    if args.released_patches:
        return check_released_patches(args.baseline)

    baseline = args.baseline or pinned_series()

    old = load_spec(baseline)
    new = load_spec(args.candidate)
    names = in_scope(new) | in_scope(old)

    if args.list_schemas:
        print(f"{len(names)} schemas in scope, of "
              f"{len(new['components']['schemas'])} in the spec:")
        for n in sorted(names):
            print(f"  {n}")
        return 0

    findings = (compare_patch if args.pinned_client else compare)(old, new, names)

    print(f"authentik {baseline} -> {args.candidate}: "
          f"{len(names)} schemas in scope of "
          f"{len(new['components']['schemas'])} in the spec")

    if not findings:
        print("no decode-breaking changes found")
        print("\nThis says the shapes are compatible, not that the behaviour is.")
        print("Confirm by running the E2E suite against the candidate.")
        return 0

    print(f"\n{len(findings)} decode-breaking change(s):\n")
    for f in findings:
        print(f"  - {f}")
    print("\nA client generated from one of these releases cannot serve the other.")
    print("See the version policy in README.md.")
    return 1


def check_released_patches(baseline: str | None) -> int:
    """Check the pinned client against every patch it may meet in the field."""
    pinned_release = baseline or pinned_client_release()
    if not re.fullmatch(r"\d{4}\.\d+\.\d+", pinned_release):
        print(f"ERROR: --baseline must be a release such as 2026.11.0, not {pinned_release!r}",
              file=sys.stderr)
        return 2
    series = pinned_release.rsplit(".", 1)[0]
    pinned = load_spec(pinned_release)

    candidates = [p for p in released_patches(series) if p != pinned_release]
    # The series branch carries the next patch before it is tagged.
    candidates.append(series)

    print(f"pinned client generated from authentik {pinned_release}; "
          f"checking {len(candidates)} newer source(s) in {series}")
    broken = 0
    for candidate in candidates:
        server = load_spec(candidate)
        names = in_scope(pinned) | in_scope(server)
        findings = compare_patch(pinned, server, names)
        label = f"{candidate} (unreleased branch)" if candidate == series else candidate
        if not findings:
            print(f"  {label}: compatible ({len(names)} schemas in scope)")
            continue
        broken += 1
        print(f"\n  {label}: {len(findings)} change(s) the pinned client cannot cope with:")
        for f in findings:
            print(f"    - {f}")

    if broken:
        print("\nAn install that updates authentik patches automatically will break on these.")
        print("Release an operator built on the newer client for this series; see the version policy.")
        return 1
    print("\nno decode-breaking changes in any released patch")
    return 0


if __name__ == "__main__":
    sys.exit(main())
