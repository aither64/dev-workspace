# Repository guidelines

## Repository structure

- `portal/` contains the Go portal and Codex App Server integration.
- `libexec/` contains the Ruby session and host-profile commands.
- `nix/` packages the application and user services.
- `test/` contains Ruby and protocol contract tests.

## Documentation

Use `skills/dev-session-documentation/SKILL.md` for substantive development and
operational work. Start from the README's documentation links. The session guide
owns lifecycle and authoring guidance; the portal guide owns browser, extension,
and host-deployment contracts. Keep those explanations current with the code.

## Portal controls

Before adding or restyling a portal control, check its existing occurrences and
reuse the established appearance and interaction behavior. Keep repeated controls
consistent in size, typography, colors, spacing, hover, keyboard focus and disabled
states; reuse their existing styles or component when available.

The portal owns common UI, workflows and backend-neutral operation interfaces.
Backend adapters implement those interfaces, mapping native protocols, provider
details and state behind them. The same supported user operation must have the
same presentation and interaction across backends, including Team and Fork.
Reuse or extend current interfaces and UI components; avoid parallel
backend-specific forms and backend-name branches in shared UI.

A genuine capability or semantic constraint may justify a conscious exception.
Record its rationale, affected UX and contract, and capability decision in the
owning interface and design documentation, and cover it in applicable checks.
Missing implementation or historical divergence alone does not justify an
exception. Handle unsupported operations explicitly; never silently fall back
to another backend or present an absent capability as available.

Compare representative adapters through shared consumer behavior. Preserve
authorization, cancellation, identities, history, receipts and retained-state
and mixed-version compatibility. Native implementations may differ; extend
only interfaces needed by current features without a speculative framework.

## Development commands

Before changing portal polling, background workers, status reads, native history
reads or retained-state decoding, read [portal performance](docs/how-to/portal-performance.md).
Include a cost/scaling assessment and an appropriate deterministic regression
check. Preserve fresh authority and recovery checks when reducing repeated work.

Use the repository's Nix environment. `nix build .#default` builds the application
without running source test suites. Run
`nix build --no-link --print-build-logs .#checks.x86_64-linux.package` for application
checks, or `nix flake check --print-build-logs` for all checks, including NixOS VMs.
Focused checks may use `go test -mod=readonly ./...`
from `portal/`, the Ruby test files under `test/`, and `node --check` for browser
JavaScript when their interpreters come from the flake.

For focused Go checks, pass `-mod=readonly` explicitly: the Nix package's
`GOFLAGS` selects vendor mode, but the source checkout has no `portal/vendor`.
Readonly mode uses the pinned module declarations and refuses updates to `go.mod`.

Do not work around a missing ambient tool. Use `nix develop` or a suitable
`nix shell` command.

## Trusted development host

The local workspace operator is trusted to administer the development host.
Root ownership of nginx credentials, TLS keys and activation state expresses
operational responsibility; it does not contain that operator. Do not add
checks or tests whose only purpose is to resist filesystem manipulation by an
already compromised local operator, such as bind-mount attacks, hardlink
attacks, physical ancestor graphs or hostile lock replacement.

Retain checks for ordinary configuration mistakes, concurrent operations,
wrong session or workspace selection, data integrity, interrupted operations
and rollback. Remote clients remain untrusted: preserve input validation,
authentication, authorization and protection of secrets. State the applicable
trust boundary in review packets and assess findings within that boundary.

This assumption covers dev-workspace itself. It does not apply to the projects
being developed, their users, containers or virtual machines.

## Compatibility

For a packaged Codex upgrade, read
[the runtime update skill](skills/update-dev-workspace-codex/SKILL.md). It routes
protocol and catalog work to codex-web's own skill.

This application manages persistent state and destructive session operations.
Changes must consider old and new package generations, rollback, operation
journals, workspace manifests, runtime authorities, Codex submission ledgers,
tmux identity and development-cluster state. Preserve existing formats unless
a versioned migration and mixed-version tests are part of the change.

Keep the browser and terminal clients on one validated Codex App Server
version. Treat the App Server protocol as experimental and validate request
shapes against schemas generated by the selected Codex package.

## Commits and tests

Use focused commits with subjects in `area: action` form. Explain the reason
and compatibility impact in the body when needed. Write commit messages to a
temporary file and pass it to `git commit -F`. Do not bypass declared hooks.

Run quick local checks before the mandatory change review. Run long
integration and deployment tests only after review findings are resolved or
explicitly accepted in the initiative state.
