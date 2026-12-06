---
name: update-dev-workspace-codex
description: Upgrade dev-workspace's packaged Codex and matching codex-web support, including naming prerequisites, package contracts and native compatibility checks.
---

# Update the packaged Codex runtime

Read AGENTS.md, docs/codex-package.md and the package-switch section of
docs/workspace-portal.md. Accept an explicit version from the parent. For an
unspecified latest version, resolve the latest stable OpenAI Codex release and
an exact llm-agents revision containing it; freeze both for this update. A moving
llm-agents main or matching version text is insufficient evidence.

## Update the dependency first

Read skills/update-codex-web/SKILL.md from the explicit codex-web checkout or
the selected source. Its canonical repository is
git@github.com:aither64/codex-web.git. Resolve that source through the declared
dependency or caller-provided root, not an assumed sibling directory. Follow
that skill for protocol, catalogs and utility isolation before consuming its
published exact commit. Return to the parent for any material scope change.

Update this repository's llm-agents lock to the frozen revision using Nix's
scoped flake update. Inspect transitive input changes and preserve unrelated
inputs, including upstream's own nixpkgs selection. Consume its Codex derivation
unchanged: do not override native sources, Cargo flags/vendor hashes, V8 or
upstream nixpkgs to repair a downstream wrapper assumption. Bind the exact raw
derivation/output, verify the complete Numtide-signed closure and demonstrate
substitution into an initially empty store with local/remote builds disabled,
fallback false and IFD disabled. Product CI's `codex-native` preflight must use
those same no-build guards before its normal selectors. A cache miss or upstream
incompatibility blocks selection; retain the working package and report the
boundary rather than silently compile or publish a private replacement.

Select the final codex-web commit in flake.nix/flake.lock and the matching
Go pseudo-version/checksum in portal/go.mod and portal/go.sum. Run go mod tidy
to remove superseded checksums and refresh nix/workspace-portal.nix vendorHash
from the final module set. Verify a fresh dependency derivation: a cached
fixed-output result can conceal a stale hash. Keep the existing pin-consistency
check passing. Publish dependencies before consumers.

## Keep package and naming contracts aligned

Evaluate the actual selected Codex version and output; inspect downstream
patches and runtime layout. Keep mkCodexPackage unless upstream satisfies the
documented materialized-resource, daemon, copy and retention contract for every
consumer. A new manifest or closed upstream issue alone does not remove it.
Treat the standalone `codex-exec-server` as an actual optional input capability,
not a version requirement. Preserve a supplied executable and manifest field;
omit both when absent, and reject a declared missing/nonexecutable or unsafe
path. Current Codex provides `codex exec-server` in its main CLI; do not compile a
different native package or synthesize a shim just to add the standalone path.
Keep the required main and code-mode executables. Treat `logs_client` as an
optional input capability: preserve and validate it byte-for-byte when supplied,
omit its paths and manifest field when absent, and reject malformed declarations.
Keep native bytes/ELF, completions,
materialized resources and original package reference retention checks.

Update naming's exact native version/source prerequisites, model catalog hash
and byte-length assertions, and actual-binary fixtures together. Preserve old
version fixtures that test retained installations. For the selected release,
require the ordinary host version to match exactly before executing even the
bundled version probe. Require the probe to return that exact version as well.
Select `ephemeral_luna_models_0172.json`, 62,432 bytes, SHA-256
`8e13505e9735049a6fd25579d30525bb8c3a1d016b00d9a0cdf98d804fa579b8`, at child
startup and preserve the immutable-file and `cmp` checks. Keep the local-only
marker, trusted home and provider selection, Luna/high, thirty-second total budget
and retry rules requiring settled execution and successful cleanup. Source or catalog checks do not certify native
naming behavior.

A managed native fixture must bind the selected executable hash, source, catalog
and version together. Retain complete identities for older runtimes still tested.
Use the measured selected package; an official reference artifact cannot replace
it. Review the complete fixture update before separately authorized native
verification. Generate the selected executable's App Server schema with
`--experimental`; checked-in schemas that omit experimental fields cannot replace
it. Review the local workspace protocol corpus as well as the dependency's public
client corpus. Do not globally
replace version strings or remove restrictions to accommodate the new release.

Document the supported package/daemon behavior, catalog boundary and recovery
contract in their existing guides. Native daemon selection can differ from the
CLI executable. Inspect actual selected daemon identity independently.

## Verify and hand off

Use declared Nix environments for focused Go/Ruby/browser and package-contract
checks. Record exact selected source/output identities. Complete and commit
intended changes and run independent final review before longer integration
checks. An orchestrating parent may perform this final review across repositories.

After review run applicable packaged checks, native utility tests and managed
naming lifecycle/positive canary checks described by the package contract and
codex-web skill. Test startup and saved-thread resume/fork across versions using
private disposable state; establish downgrade reader support before recommending
an older binary for recovery. Keep retained roots and shared credentials intact.

Return the published runtime and codex-web commits, exact llm-agents/Codex
identities, catalogs, checks and deployment constraints. Host configuration and
application profile selection belong to their consumers. Changed native
invocations require idle-session activation; application recovery is forward-only.
