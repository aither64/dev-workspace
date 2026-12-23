# Managed snajpagent provider configuration

The host resolves an authorized gateway profile and selections before calling
`Prepare`. The `codex` profile uses device login at the official ChatGPT Codex
endpoint. The supervisor supplies the workspace enrollment directory through
the native launch contract. The `codex-lb` profile uses the configured `/v1`
gateway with an absolute reference to its separate private key file. The host
authorizes that endpoint, transport and file and keeps the file readable only
within the intended credential boundary.

Give `Prepare` the exact primary provider ID, model and reasoning effort. An
optional fallback selects an exact ordinary Codex model and effort. `Daybreak`
adds `fallback_daybreak = true` to `[provider codex]`. The native owner decides
fallback eligibility and checks the account, model and effort against its
authenticated catalog. The caller must select a native revision that recognizes
this key before enabling it. For upstream versions that lack the key, leave
`Daybreak` false and the generated INI omits it.

`Prepare` returns the INI for caller-owned private publication and a separate
list of configured profile IDs and authentication kinds. The function performs
no file or network reads. Treat profile configuration as distinct from local
enrollment, account entitlement and a successful provider request. Keep the
INI within the host and use the native owner for changes to a running session.

`PrepareFixedGateway` renders the gateway alone for newly frozen fixed Team
IRC workers. The gateway-only protected reader requires retained API-key
snapshots for every configured provider. A subscription stanza alone makes
these pages unavailable even with the gateway selected. The launcher still supplies
the private workspace auth directory. The native auth-directory observation
is optional for this gateway configuration, and subscription enrollment is a
separate check for subscription consumers.

For a qualified Full team with native subscription fallback, the portal
copies the installed launch menu and uses each role's exact gateway model
and effort as its initial selection. `PrepareSelectable` renders the two
profiles and the Daybreak selector into that worker's launch digest. Full
workers keep primary selection locked. The original creation receipt and
worker stage distinguish this mode from gateway-only Full, including during
recovery. The selected package must qualify mixed Full before the portal can
reserve or start those workers.

The portal appends the worker's saved IRC identities before comparing the
configuration digest. It can reproduce the earlier two-profile INI for a
receipt or roster row that committed those exact bytes. Existing workers
retain their original configuration and grants through recovery.

`TestNativeConfigParsing` uses the pinned executables' local `login status`
command with a disposable dotdir and a synthetic gateway key. Set
`SNAJPAGENT_CONFIG_MASTER_BIN` to the upstream master package at `a7c2d628` and
`SNAJPAGENT_CONFIG_DAYBREAK_BIN` to the tested native package that contains the
fallback flag.
