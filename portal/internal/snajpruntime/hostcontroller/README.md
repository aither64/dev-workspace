# Portal-side snajpagent host controller

The controller accepts admitted session identity, the exact application
closure and the installed host helper path from the lifecycle caller.
Provision the owner-private instance, scratch and request directories at the
paths documented by the host module. Verify that the exact request
`package-root` is registered for GC protection before calling `Prepare` and
keep the protection while the launch is retained. The controller checks the
link path and its target. GC registration and its verification remain with
the caller. [Host module and wire contract](../../../../docs/snajpagent-runtime-host.md)

`Prepare` writes one mode-0600 `launch.json` using the supervisor's schema-1
descriptor. It returns an exact instance, request and SHA-256 reference.
Keep that reference with the admitted descriptor before invoking start.
Reusing the same request ID succeeds only when the exact bytes match.
`ValidateRequest` reopens the existing snapshot without writing it.
`Inspect` only invokes the fixed read-only host verb. An absent request,
a rejected command and an unknown effect leave recovery to the caller.

`Start` uses the saved descriptor and reference. For ordinary same-instance
resume it first observes the exact stopped predecessor supplied by the
caller. `Stop` compares the supplied request, boot, invocation and cgroup
with a fresh inspect before passing the exact fence to the host helper.
A stopped observation can still require the exact stop replay to persist
the native drain receipt. The installed helper owns final native admission
and serialization. It can refuse an operation if the observations have
changed. The controller leaves scratch, socket cleanup and lifecycle
fences with their existing owners.

After a boot change, the managed caller keeps its launch exclusion and records
`HostIssued` before calling `StartCold`. If an abandoned `control.sock` is
present in the private instance directory, the controller rechecks the exact
earlier request with `InspectCold`. A single local connection attempt sends
no payload. Only a refused connection and the same verified socket allow
replacement. The controller checks admission again, removes the name relative
to the pinned directory, and syncs the directory before issue. The privileged
helper repeats the host checks before the single Start. Reconcile uncertainty
through passive `Inspect` of the same staged successor.

For an explicitly admitted preserved-context recovery, `StartRecovery` uses
the qualified additive `start-update` executable. The caller must establish
independent package and stopped-cohort authority and retain exclusion before
issue. The predecessor boot must match the running kernel, and the original
helper must confirm the exact current stopped invocation. The additive helper
uses the original root ledger, unit and lock to verify the durable drain and
the exact package pair. Reconcile a lost reply using the incumbent `Inspect`
on the saved successor request.

Host `running` is distinct from application readiness. After a successful
passive supervisor exchange, compare the exact descriptor, digest, boot,
invocation, cgroup and PID using `VerifyReady`. Pass a fresh host observation
and the Unix peer's independently obtained UID, PID and live process-start
tick. The caller owns obtaining those kernel credentials and reading the
supervisor protocol. The pure comparison grants no effect authority.
[Supervisor observation contract](../supervisor/README.md)

The focused check uses a temporary filesystem and fake helper:

```sh
nix develop --offline --command go -C portal test -mod=readonly ./internal/snajpruntime/hostcontroller
```
