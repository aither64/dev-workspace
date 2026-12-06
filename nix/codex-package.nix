# Work around missing complete-package metadata/resources in llm-agents, as
# required by the upstream native daemon, without changing Codex Rust code:
# https://github.com/numtide/llm-agents.nix/issues/9887
# https://github.com/numtide/llm-agents.nix/pull/9889
# https://github.com/openai/codex/issues/48050
# Remove only when the selected llm-agents output is complete and daemon-copyable
# with materialized helpers; migrate workspace and system consumers to it first.
# Require existing startup/resume/fork, manifest/helper/copy and closure-retention
# checks, preserving roots/dependencies and regression coverage. Issue closure or
# a newer CLI version alone is insufficient. See ../docs/codex-package.md.
{ pkgs, codex }:
let
  inherit (pkgs) lib;
  requiredExecutables = [
    "codex"
    "codex-code-mode-host"
  ];
  manifest = pkgs.writeText "codex-package.json" (
    builtins.toJSON ({
      layoutVersion = 1;
      version = codex.version;
      target = pkgs.stdenv.hostPlatform.rust.rustcTarget;
      variant = "codex";
      entrypoint = "bin/codex";
      resourcesDir = "codex-resources";
      pathDir = "codex-path";
    })
  );
  assemblyScript = pkgs.writeText "assemble-codex-package" ''
    set -euo pipefail
    source=${codex}/libexec/codex
    runtime="$out/libexec/codex"

    require_executable() {
      if [ ! -f "$1" ] || [ ! -x "$1" ]; then
        echo "codex-package: missing required executable: $1" >&2
        exit 1
      fi
    }

    for executable in ${lib.escapeShellArgs requiredExecutables}; do
      require_executable "$source/bin/$executable"
    done
    # Optional helper declarations must name their exact conventional paths.
    # Undeclared files are still preserved as input capabilities.
    has_exec_server=false
    has_logs_client=false
    if [ -e "$source/codex-package.json" ] || [ -L "$source/codex-package.json" ]; then
      if ! ${pkgs.jq}/bin/jq -e '
        type == "object" and
        ((has("execServer") | not) or .execServer == "bin/codex-exec-server") and
        ((has("logsClient") | not) or .logsClient == "bin/logs_client")
      ' "$source/codex-package.json" >/dev/null; then
        echo "codex-package: invalid optional executable declaration" >&2
        exit 1
      fi
      has_exec_server=$(${pkgs.jq}/bin/jq -r 'has("execServer")' "$source/codex-package.json")
      has_logs_client=$(${pkgs.jq}/bin/jq -r 'has("logsClient")' "$source/codex-package.json")
    fi
    # The CLI provides `codex exec-server`; a standalone executable is optional.
    if [ "$has_exec_server" = true ] || [ -e "$source/bin/codex-exec-server" ] || [ -L "$source/bin/codex-exec-server" ]; then
      require_executable "$source/bin/codex-exec-server"
      has_exec_server=true
    fi
    if [ "$has_logs_client" = true ] || [ -e "$source/bin/logs_client" ] || [ -L "$source/bin/logs_client" ]; then
      require_executable "$source/bin/logs_client"
      has_logs_client=true
    fi
    require_executable ${pkgs.ripgrep}/bin/rg
    ${lib.optionalString pkgs.stdenv.hostPlatform.isLinux ''
      require_executable ${pkgs.bubblewrap}/bin/bwrap
    ''}

    mkdir -p "$out/bin" "$runtime"
    # Daemon package copies reject escaping links, including directory links.
    cp -RL --preserve=mode,timestamps "$source/." "$runtime/"
    find "$runtime" -type d -exec chmod u+w {} +
    mkdir -p "$runtime/codex-resources" "$runtime/codex-path"
    cp -L --remove-destination ${pkgs.ripgrep}/bin/rg "$runtime/codex-path/rg"
    ${lib.optionalString pkgs.stdenv.hostPlatform.isLinux ''
      cp -L --remove-destination ${pkgs.bubblewrap}/bin/bwrap "$runtime/codex-resources/bwrap"
    ''}
    rm -f "$runtime/codex-package.json"
    ${pkgs.jq}/bin/jq --argjson hasExecServer "$has_exec_server" \
      --argjson hasLogsClient "$has_logs_client" '
      . + (if $hasExecServer then {execServer: "bin/codex-exec-server"} else {} end)
        + (if $hasLogsClient then {logsClient: "bin/logs_client"} else {} end)
    ' ${manifest} > "$runtime/codex-package.json"
    if [ -n "$(find "$runtime" -type l -print -quit)" ]; then
      echo "codex-package: runtime root still contains a symlink" >&2
      exit 1
    fi

    makeWrapper "$runtime/bin/codex" "$out/bin/codex" \
      ${lib.optionalString pkgs.stdenv.hostPlatform.isLinux ''
        --prefix PATH : ${lib.makeBinPath [ pkgs.bubblewrap ]}
      ''}
    ln -s "$runtime/bin/codex-code-mode-host" "$out/bin/codex-code-mode-host"
    if [ "$has_logs_client" = true ]; then
      ln -s "$runtime/bin/logs_client" "$out/bin/logs_client"
    fi
    if [ "$has_exec_server" = true ]; then
      ln -s "$runtime/bin/codex-exec-server" "$out/bin/codex-exec-server"
    fi
    ln -s ${codex}/share "$out/share"
  '';
in
assert lib.assertMsg (
  pkgs.stdenv.hostPlatform.system == "x86_64-linux"
) "mkCodexPackage currently supports the x86_64-linux native Codex layout only";
pkgs.runCommand "codex-package-${codex.version}"
  {
    inherit (codex) version;
    nativeBuildInputs = [ pkgs.makeWrapper ];
    passthru = { inherit assemblyScript; };
    meta = (codex.meta or { }) // {
      platforms = [ "x86_64-linux" ];
    };
  }
  ''
    source ${assemblyScript}
  ''
