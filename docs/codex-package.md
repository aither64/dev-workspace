# Codex runtime package

Use the [runtime update skill](../skills/update-dev-workspace-codex/SKILL.md)
for a version upgrade. It delegates protocol and catalog maintenance to the
selected codex-web source's update skill.

`lib.mkCodexPackage { pkgs; codex; }` assembles a complete runtime package from
an already selected upstream Codex output. It copies the native executables
without rebuilding Rust, changing their ELF interpreter or RPATH, or stripping
store references. The supported host platform is `x86_64-linux`.

`lib.mkPackage` uses this helper once for the workspace's bundled Codex.
System configurations can pass their selected Codex output to the same helper.
Each consumer supplies its own `pkgs`, so equal Codex versions can have different
dependency closures.

The pinned Numtide `llm-agents.nix` input selects Codex 0.180.0. Its
`packages.x86_64-linux.codex` is consumed unchanged, including its own nixpkgs,
source, patches, Cargo dependencies and V8 inputs. The workspace's
`packages.x86_64-linux.codex-native` exposes that exact raw derivation for the
workspace assembly, the `codex-package` check and cache admission.

## Native cache policy

Each update pins an exact published Numtide revision containing the supported
Codex version and refreshes only that input's dependency subtree. Before product
checks, verify its complete signed native closure in `https://cache.numtide.com`
using the published `niks3.numtide.com-1` key and demonstrate substitution into an
initially empty store. Version text or cache metadata alone does not establish a
successful download. Keep unrelated root nixpkgs, Pi and codex-web pins unchanged
unless their own compatibility update is selected.

Every consuming CI job first requires the raw native output with builds disabled:

```sh
nix build --no-link --print-build-logs --no-write-lock-file \
  --max-jobs 0 --builders '' --option fallback false \
  --option allow-import-from-derivation false .#codex-native
```

A cache miss or incompatible upstream package blocks the update. Do not silently
override native sources, Cargo flags, vendor hashes, V8 inputs or upstream
nixpkgs, and do not replace the public cache with a private build. Keep the
working selection until upstream is ready or an explicit exception is approved.
The later product checks build their ordinary application and fixture work;
they do not compile native Codex. Changing the native derivation at the same
version still requires new identity and affected native acceptance evidence.

## Upstream packaging and removal

The helper is a downstream workaround for missing complete-package metadata
and resources in the selected llm-agents output. It leaves Codex Rust code
unchanged. It supplies a daemon-copyable runtime layout and materialized helpers. See
[llm-agents issue #9887](https://github.com/numtide/llm-agents.nix/issues/9887),
[the proposed complete-layout packaging in PR #9889](https://github.com/numtide/llm-agents.nix/pull/9889)
and [Codex issue #48050](https://github.com/openai/codex/issues/48050).

Remove the helper only when the selected llm-agents Codex output itself provides
a complete, daemon-copyable package with materialized helpers. Both workspace
and system consumers must use that output directly and pass the existing
normal-startup, resume/fork, manifest/helper/copy and closure-retention checks.
Issue closure or a newer CLI version alone is insufficient. Migrate both
consumers before removing the helper. Preserve retained roots and their
dependencies, and keep the regression coverage.

## Runtime layout

The package has these paths:

```text
bin/codex
bin/codex-code-mode-host
bin/codex-exec-server             only when supplied by the input
bin/logs_client                   only when supplied by the input
share/                           upstream shell completions
libexec/codex/
  codex-package.json
  bin/codex                      native executable
  bin/codex-code-mode-host        native executable
  bin/codex-exec-server           optional native executable
  bin/logs_client                 optional native executable
  codex-path/rg
  codex-resources/bwrap
```

The public Codex launcher forwards arguments to this output's native entrypoint
and puts bubblewrap on `PATH`. The helper commands and completions keep their
existing public interfaces. Missing required `codex` or
`codex-code-mode-host` executables fail assembly.
The standalone `codex-exec-server` is an input capability, independent of version.
Codex 0.180.0 also supplies `codex exec-server` through the main CLI; its daemon
and local execution do not require the separate executable. Assembly preserves
one when actually supplied. An input manifest declaring it must use the exact
`bin/codex-exec-server` path and supply an executable there; missing,
nonexecutable or unsafe declarations refuse assembly. No shim is synthesized.
Retained packages with the standalone executable keep that interface.
`logs_client` is also an optional input capability. When present, it must be an
executable regular-file target and is copied byte-for-byte to both runtime and
public paths. An input manifest may declare only `logsClient = "bin/logs_client"`;
missing, nonexecutable, dangling or unsafe declarations refuse assembly. When
the input omits the capability, both paths and the manifest field are absent.
The helper never borrows an older binary or synthesizes a replacement.

The manifest contains `layoutVersion = 1`, the input's `version`, the host Rust
`target`, `variant = "codex"`, `entrypoint = "bin/codex"`,
`resourcesDir = "codex-resources"` and `pathDir = "codex-path"`. When the input
supplies the standalone executable it also contains
`execServer = "bin/codex-exec-server"`; otherwise both the optional executable
and field are absent. A supplied log client similarly adds
`logsClient = "bin/logs_client"`. These fields follow input capabilities rather
than version thresholds. See
the [upstream package layout](https://github.com/openai/codex/blob/rust-v0.180.0/scripts/codex_package/README.md).

The runtime root retains resources supplied by the input. File and directory
links are dereferenced during copying; no symlinks remain anywhere below
`libexec/codex`. Public links outside that root are allowed. Ripgrep and Linux
bubblewrap are regular files at the paths above so the native daemon can copy
the runtime root without links that escape its package.

## Daemon selection and dependency retention

The selected llm-agents package patches native daemon installation to use its
original immutable Nix-store runtime in place. It disables upstream release
updates for that selection and attempts to register a native daemon GC root.
The assembled executable retains the original package's embedded store reference,
so Nix retains that package and its dependencies as part of the assembly closure.
The native daemon can therefore execute the original output rather than the
materialized assembly. Check its actual executable independently.

Retained daemons from older package generations can still use runtime copies
under `$CODEX_HOME/packages/app-server-daemon/`. These copies retain their ELF
interpreter, libraries and embedded store references. Copying files into
`CODEX_HOME` does not create a Nix GC root.

Workspace activation retains the selected assembled Codex output through
`~/.local/state/dev-workspaces/codex/current`. A deployment using a different
user namespace has the same path under its selected state root. Ordinary
application profile generations retain their bundled Codex outputs; system
generations independently retain the system Codex package and its closure.
The current root also protects an independently selected workspace Codex for
future restarts. Activation does not create a separate numeric Codex history.

On Linux, Nix discovers running store executables and their mapped/open store
dependencies through `/proc` and retains their reference closures. An idle
running process has this protection too. A copied executable outside the store
is not itself a root; its actual mapped/open store dependencies receive runtime
protection. Selected restart targets still need their current or ordinary
profile roots. Native daemon copies and their selection remain separately owned.

The [coordination collector](coordination-operations.md#payload-collection)
retires recognized legacy numeric Codex roots after pending recovery settles.
It unlinks redundant roots without deleting store contents, pruning native
copies, restarting daemons or waiting for old processes to exit. Ordinary Nix
GC determines which closures remain live. Inspect an assembled output and its
dependencies without running garbage collection:

```sh
assembled=$(readlink -f "$workspace_package/libexec/codex")
nix-store --query --references "$assembled"
nix-store --query --requisites "$assembled"
```

Here `workspace_package` is the selected workspace application output. For a
system-only consumer, inspect its assembled Codex output directly.

The package pin selects the workspace's explicit App Server and terminal pair.
Retained native daemon state or an already-running daemon can still select a
different executable. Check its version and store identity separately from the
public command's `--version`; assembly alone does not establish what is running.

## Verification and recovery

The `codex-package` flake check verifies the manifest, executable bytes and
native identity, completions, launcher targets and input/output version. It
also covers materializing file and directory links and rejecting a missing
required executable. Native daemon startup and persisted-state compatibility
need separate probes with a private disposable `CODEX_HOME`.

`checks.x86_64-linux.codex-package-fixture` exercises the same assembly script
without compiling Codex. It covers retained older layouts, optional log-client
present/absent cases and standalone exec-server cases with linked fixtures. It
compares copied executable and resource bytes and rejects missing required
executables, malformed optional declarations and dangling or nonexecutable targets.
It does not replace the actual-package ELF, version and completion comparisons,
or the native startup, daemon and retained-state compatibility checks.

Workspace recovery remains forward-only: repeat an interrupted supported
`workspace-host switch` or select a corrected newer package. Preserve transition
journals, the current Codex root and required application profiles. Pending JSON
records the retry target but is not a GC root; existing selected-package and
prepared-operation protection retains that target. A valid pending transition
postpones legacy Codex root collection, and malformed pending state refuses
collection. See the [portal recovery guide](workspace-portal.md#user-profile-state)
for the supported entry points. System recovery uses its retained system
generation; whether an older Codex can read newer state must be established
separately on disposable state before using that recovery path.

Workspace package switches compare the candidate's resolved native executable
and launch contract, rather than its CLI version string or package path. With
the live-switch contract, an unchanged native invocation preserves the running
App Server and terminal clients. The initial cutover from an older package and
any changed invocation require idle sessions; see
[switching while threads are active](workspace-portal.md#switching-while-codex-threads-are-active).

## Session naming release boundary

The portal's session namer uses a portal-owned, naming-only App Server with
exact Codex 0.180.0 and `gpt-6-luna`/`high` through codex-web's
`RunPromptedEphemeralTurn`. The package installs codex-web's derived Luna catalog
as `share/workspace-portal/codex-models.json`. The
[preparation contract](session-preparations.md#naming-and-reservation) defines
the fixed restrictions, disabled Responses Lite mode and startup
catalog checks, and links to codex-web's exact metadata contract. A startup CLI
override selects the native static models manager for this child; the ordinary
App Server retains its dynamic catalog. The helper checks the immutable file
and startup `sessionFlags` origin before inference. It does not patch Codex or
rewrite shared Codex home.
Naming instructions tell the model to treat the request as data and avoid tools,
files, commands, browsing, delegation and questions. The private call retains
its fixed restrictions and rejects interactive requests, but native tools can
remain available. The prompted contract makes no guarantee about native tool
registration, tool attempts or their effects. Global user instructions remain
trusted serving-instance policy. CodeModeOnly models are unsupported because
yielded cells can survive completed turns without a supported scoped stop/join
operation. Codex-web's strict `RunEphemeralTurn` API retains its separate
supported 0.163 contract. Earlier 0.163/0.164/0.165 callers retain their original
catalogs. The 0.180.0 and 0.177.3 catalogs are identical. Both use
`ephemeral_luna_models_0177.json`,
62,432 bytes, SHA-256
`6ee3502083c2d11d597e370823db0ea850a77c56b621d9ea07fff7e87214814a`.
The catalog preserves upstream Luna metadata, including its priority, except for the three transformations
defined in the preparation contract. The catalog hash does not identify the
executable's version or establish native tool isolation.

When a separate portal serves a retained runtime, the verified portal
executable selects the package for both the naming child and its catalog.
The registered runtime still owns ordinary Codex provider settings and
saved sessions.

Naming startup also requires the ordinary App Server version supplied by the
host through `--codex-version` to be exactly `0.180.0`. A missing or mismatched
version leaves naming unavailable without running the bundled executable,
including its version probe. This prevents different native versions from
writing the shared Codex home during the supported
[staged package switch](workspace-portal.md#native-changing-transitions-and-unresolved-submissions).
The child's own exact-version probe remains required.

Each managed native fixture applies to its recorded executable hash, source,
catalog and version. A retained older fixture cannot certify 0.180.0. When updating
a fixture, bind all four identities to the measured selected package and review
the complete change before native verification. An official reference artifact
cannot substitute for the selected numtide package.

The tagged reporting/state-upgrade fixture takes the exact 0.180.0 executable in
`LIVE_SWITCH_CODEX` and the retained exact 0.177.3 executable in
`LIVE_SWITCH_PREVIOUS_CODEX`. It creates messages, settings and thread identities
with 0.177.3, then resumes and forks them with 0.180.0 one native process at a time.
Its old-reader check runs only on a full disposable snapshot taken after the
upgrade; it establishes readability, not downgrade write safety.

Before enabling a candidate deployment, run the codex-web protocol corpus and
fixed restriction-key/type validator against that candidate's App Server schema,
generated with `--experimental`, and `core/config.schema.json`. After mandatory review, run the
tagged exact-binary mock-provider fixture described in codex-web's technical
reference. Record the exact native binary hash, assembled package/profile and
supported catalog metadata, actual advertised tool schemas, dispatch behavior,
question rejection and ephemeral teardown evidence. Include the startup
catalog path/origin, local-only child launch and actual managed-service
start/loss/stop/forced-exit checks with ordinary-daemon continuity when those
contracts change. Synthetic tests do not establish real-provider adherence to
the instructions or naming latency. A real positive naming canary is optional,
separately authorized validation using the same child, packaged instructions and
model within the thirty-second budget. Failed required checks or unsupported
runtime behavior block release. Naming errors stop preparation before reservation
and preserve the request for retry or a custom name.

The child reads the workspace-private account/provider configuration and
uses the pinned version's local-only launch marker; credentials are not copied
into a new home or passed in argv. The portal owns its process group and join,
including early child exit and portal failure. Native ephemeral storage excludes
resumable conversations but its separate SQLite diagnostics can retain input
and identity in plaintext. The existing local logger remains enabled, and its
periodic pruning does not guarantee an erasure deadline. See the
[preparation contract](session-preparations.md#naming-and-reservation) for runtime
ownership, naming-input bounds and native logging semantics.

MCP names are captured once per bounded naming call. Pause/stop naming through
the existing portal service or supported package transition before changing MCP
configuration. Finish that reconfiguration while no naming call is active;
fresh calls capture and disable all literal names then present. This support
condition does not include deliberate administrator reconfiguration during a
call. Use the existing service/package procedures, without a global config
lease or another process manager. Package-generation cancellation must prevent
the old worker from publishing a name or reservation.
