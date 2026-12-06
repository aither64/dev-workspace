{
  codex,
  mkCodexPackage,
  pkgs,
}:
let
  inherit (pkgs) lib;
  requiredExecutables = [
    "codex"
    "codex-code-mode-host"
  ];
  assembled = mkCodexPackage { inherit pkgs codex; };
  baseInput = pkgs.runCommand "codex-base-input" { version = "0.171.0"; } ''
    mkdir -p "$out/libexec/codex" "$out/payload/bin" "$out/payload/resources" \
      "$out/share/bash-completion/completions" "$out/share/fish/vendor_completions.d" \
      "$out/share/zsh/site-functions"
    for executable in codex codex-code-mode-host; do
      ln -s ${pkgs.coreutils}/bin/true "$out/payload/bin/$executable"
    done
    printf 'bundled resource\n' > "$out/payload/resources/bundled"
    ln -s "$out/payload/bin" "$out/libexec/codex/bin"
    ln -s "$out/payload/resources" "$out/libexec/codex/codex-resources"
    ln -s "$out/payload/resources/bundled" "$out/libexec/codex/resource-link"
    touch "$out/share/bash-completion/completions/codex.bash" \
      "$out/share/fish/vendor_completions.d/codex.fish" "$out/share/zsh/site-functions/_codex"
  '';
  linkedInput = baseInput.overrideAttrs (old: {
    buildCommand = old.buildCommand + ''
      ln -s ${pkgs.coreutils}/bin/true "$out/payload/bin/logs_client"
    '';
  });
  linkedPackage = mkCodexPackage {
    inherit pkgs;
    codex = linkedInput;
  };
  declaredLogsInput = linkedInput.overrideAttrs (old: {
    buildCommand = old.buildCommand + ''
      printf '%s\n' '{"logsClient":"bin/logs_client"}' > "$out/libexec/codex/codex-package.json"
    '';
  });
  declaredLogsPackage = mkCodexPackage {
    inherit pkgs;
    codex = declaredLogsInput;
  };
  absentLogsInput = baseInput.overrideAttrs { version = "0.174.0"; };
  absentLogsPackage = mkCodexPackage {
    inherit pkgs;
    codex = absentLogsInput;
  };
  executorInput = linkedInput.overrideAttrs (old: {
    version = "0.172.0";
    buildCommand = old.buildCommand + ''
      ln -s ${pkgs.coreutils}/bin/true "$out/payload/bin/codex-exec-server"
    '';
  });
  executorPackage = mkCodexPackage {
    inherit pkgs;
    codex = executorInput;
  };
  declaredExecutorInput = executorInput.overrideAttrs (old: {
    buildCommand = old.buildCommand + ''
      printf '%s\n' '{"execServer":"bin/codex-exec-server"}' > "$out/libexec/codex/codex-package.json"
    '';
  });
  declaredExecutorPackage = mkCodexPackage {
    inherit pkgs;
    codex = declaredExecutorInput;
  };
  cliOnlyInput = linkedInput.overrideAttrs { version = "0.172.0"; };
  cliOnlyPackage = mkCodexPackage {
    inherit pkgs;
    codex = cliOnlyInput;
  };
  missingExecutorInput = cliOnlyInput.overrideAttrs (old: {
    buildCommand = old.buildCommand + ''
      printf '%s\n' '{"execServer":"bin/codex-exec-server"}' > "$out/libexec/codex/codex-package.json"
    '';
  });
  missingExecutorPackage = mkCodexPackage {
    inherit pkgs;
    codex = missingExecutorInput;
  };
  nonExecutableInput = cliOnlyInput.overrideAttrs (old: {
    buildCommand = old.buildCommand + ''
      cp ${pkgs.coreutils}/bin/true "$out/payload/bin/codex-exec-server"
      chmod -x "$out/payload/bin/codex-exec-server"
    '';
  });
  nonExecutablePackage = mkCodexPackage {
    inherit pkgs;
    codex = nonExecutableInput;
  };
  unsafeExecutorInput = executorInput.overrideAttrs (old: {
    buildCommand = old.buildCommand + ''
      printf '%s\n' '{"execServer":"../codex-exec-server"}' > "$out/libexec/codex/codex-package.json"
    '';
  });
  unsafeExecutorPackage = mkCodexPackage {
    inherit pkgs;
    codex = unsafeExecutorInput;
  };
  declaredMissingLogsInput = absentLogsInput.overrideAttrs (old: {
    buildCommand = old.buildCommand + ''
      printf '%s\n' '{"logsClient":"bin/logs_client"}' > "$out/libexec/codex/codex-package.json"
    '';
  });
  declaredMissingLogsPackage = mkCodexPackage {
    inherit pkgs;
    codex = declaredMissingLogsInput;
  };
  nonExecutableLogsInput = absentLogsInput.overrideAttrs (old: {
    buildCommand = old.buildCommand + ''
      cp ${pkgs.coreutils}/bin/true "$out/payload/bin/logs_client"
      chmod -x "$out/payload/bin/logs_client"
    '';
  });
  nonExecutableLogsPackage = mkCodexPackage {
    inherit pkgs;
    codex = nonExecutableLogsInput;
  };
  danglingLogsInput = absentLogsInput.overrideAttrs (old: {
    buildCommand = old.buildCommand + ''
      ln -s "$out/payload/bin/missing" "$out/payload/bin/logs_client"
    '';
  });
  danglingLogsPackage = mkCodexPackage {
    inherit pkgs;
    codex = danglingLogsInput;
  };
  invalidLogsInputs = builtins.mapAttrs (
    name: value:
    absentLogsInput.overrideAttrs (old: {
      name = "codex-invalid-logs-${name}";
      buildCommand = old.buildCommand + ''
        printf '%s\n' ${lib.escapeShellArg (builtins.toJSON { logsClient = value; })} \
          > "$out/libexec/codex/codex-package.json"
      '';
    })
  ) {
    "null" = null;
    number = 1;
    absolute = "/bin/logs_client";
    traversal = "../logs_client";
    other = "bin/other";
  };
  invalidLogsPackages = builtins.mapAttrs (
    _: input: mkCodexPackage { inherit pkgs; codex = input; }
  ) invalidLogsInputs;
  missingMainInput = pkgs.runCommand "codex-missing-main-input" { version = "0.174.0"; } ''
    mkdir -p "$out/libexec/codex/bin"
    ln -s ${pkgs.coreutils}/bin/true "$out/libexec/codex/bin/codex-code-mode-host"
  '';
  missingMainPackage = mkCodexPackage {
    inherit pkgs;
    codex = missingMainInput;
  };
  missingCodeModeInput = pkgs.runCommand "codex-missing-code-mode-input" { version = "0.174.0"; } ''
    mkdir -p "$out/libexec/codex/bin"
    ln -s ${pkgs.coreutils}/bin/true "$out/libexec/codex/bin/codex"
  '';
  missingCodeModePackage = mkCodexPackage {
    inherit pkgs;
    codex = missingCodeModeInput;
  };
  fixture =
    pkgs.runCommand "dev-workspace-codex-package-fixture"
      {
        nativeBuildInputs = [
          pkgs.diffutils
          pkgs.findutils
          pkgs.jq
        ];
      }
      ''
        for runtime in ${linkedPackage}/libexec/codex ${declaredLogsPackage}/libexec/codex \
          ${cliOnlyPackage}/libexec/codex ${executorPackage}/libexec/codex \
          ${declaredExecutorPackage}/libexec/codex ${absentLogsPackage}/libexec/codex; do
          test -z "$(find "$runtime" -type l -print -quit)"
          for executable in codex codex-code-mode-host; do
            cmp "$runtime/bin/$executable" ${pkgs.coreutils}/bin/true
          done
          cmp "$runtime/codex-resources/bundled" ${linkedInput}/payload/resources/bundled
          cmp "$runtime/resource-link" ${linkedInput}/payload/resources/bundled
        done
        jq -e '. == {layoutVersion: 1, version: "0.171.0", target: "x86_64-unknown-linux-gnu",
          variant: "codex", entrypoint: "bin/codex", logsClient: "bin/logs_client",
          resourcesDir: "codex-resources", pathDir: "codex-path"}' \
          ${linkedPackage}/libexec/codex/codex-package.json >/dev/null
        cmp ${linkedPackage}/libexec/codex/codex-package.json \
          ${declaredLogsPackage}/libexec/codex/codex-package.json
        cmp ${linkedPackage}/libexec/codex/bin/logs_client ${pkgs.coreutils}/bin/true
        test "$(readlink -f ${linkedPackage}/bin/logs_client)" = \
          ${linkedPackage}/libexec/codex/bin/logs_client
        test ! -e ${linkedPackage}/bin/codex-exec-server
        jq -e '.version == "0.172.0" and .logsClient == "bin/logs_client" and (has("execServer") | not)' \
          ${cliOnlyPackage}/libexec/codex/codex-package.json >/dev/null
        test ! -e ${cliOnlyPackage}/libexec/codex/bin/codex-exec-server
        test ! -e ${cliOnlyPackage}/bin/codex-exec-server
        jq -e '.version == "0.174.0" and (has("logsClient") | not) and (has("execServer") | not)' \
          ${absentLogsPackage}/libexec/codex/codex-package.json >/dev/null
        test ! -e ${absentLogsPackage}/libexec/codex/bin/logs_client
        test ! -e ${absentLogsPackage}/bin/logs_client
        jq -e '. == {layoutVersion: 1, version: "0.172.0", target: "x86_64-unknown-linux-gnu",
          variant: "codex", entrypoint: "bin/codex", execServer: "bin/codex-exec-server",
          logsClient: "bin/logs_client",
          resourcesDir: "codex-resources", pathDir: "codex-path"}' \
          ${executorPackage}/libexec/codex/codex-package.json >/dev/null
        cmp ${executorPackage}/libexec/codex/bin/codex-exec-server ${pkgs.coreutils}/bin/true
        test "$(readlink -f ${executorPackage}/bin/codex-exec-server)" = \
          ${executorPackage}/libexec/codex/bin/codex-exec-server
        cmp ${executorPackage}/libexec/codex/codex-package.json \
          ${declaredExecutorPackage}/libexec/codex/codex-package.json
        cmp ${declaredExecutorPackage}/libexec/codex/bin/codex-exec-server ${pkgs.coreutils}/bin/true

        # Execute the real assembly script without depending on failed derivations.
        if out="$TMPDIR/missing-main-output" ${pkgs.bash}/bin/bash ${missingMainPackage.assemblyScript} > missing-main.log 2>&1; then
          echo "assembly accepted an input without codex" >&2
          exit 1
        fi
        grep -F 'codex-package: missing required executable:' missing-main.log
        grep -F '/bin/codex' missing-main.log
        if out="$TMPDIR/missing-code-mode-output" ${pkgs.bash}/bin/bash ${missingCodeModePackage.assemblyScript} > missing-code-mode.log 2>&1; then
          echo "assembly accepted an input without codex-code-mode-host" >&2
          exit 1
        fi
        grep -F 'codex-package: missing required executable:' missing-code-mode.log
        grep -F '/bin/codex-code-mode-host' missing-code-mode.log
        if out="$TMPDIR/missing-logs-output" ${pkgs.bash}/bin/bash ${declaredMissingLogsPackage.assemblyScript} > missing-logs.log 2>&1; then
          echo "assembly accepted a declared but missing logs_client" >&2
          exit 1
        fi
        grep -F 'codex-package: missing required executable:' missing-logs.log
        grep -F '/bin/logs_client' missing-logs.log
        if out="$TMPDIR/nonexecutable-logs-output" ${pkgs.bash}/bin/bash ${nonExecutableLogsPackage.assemblyScript} > nonexecutable-logs.log 2>&1; then
          echo "assembly accepted a nonexecutable logs_client" >&2
          exit 1
        fi
        grep -F 'codex-package: missing required executable:' nonexecutable-logs.log
        grep -F '/bin/logs_client' nonexecutable-logs.log
        if out="$TMPDIR/dangling-logs-output" ${pkgs.bash}/bin/bash ${danglingLogsPackage.assemblyScript} > dangling-logs.log 2>&1; then
          echo "assembly accepted a dangling logs_client" >&2
          exit 1
        fi
        grep -F 'codex-package: missing required executable:' dangling-logs.log
        grep -F '/bin/logs_client' dangling-logs.log
        ${lib.concatStringsSep "\n" (lib.mapAttrsToList (name: package: ''
          if out="$TMPDIR/invalid-logs-${name}-output" ${pkgs.bash}/bin/bash ${package.assemblyScript} > invalid-logs-${name}.log 2>&1; then
            echo "assembly accepted invalid logsClient case ${name}" >&2
            exit 1
          fi
          grep -F 'codex-package: invalid optional executable declaration' invalid-logs-${name}.log
        '') invalidLogsPackages)}
        if out="$TMPDIR/missing-executor-output" ${pkgs.bash}/bin/bash ${missingExecutorPackage.assemblyScript} > missing-executor.log 2>&1; then
          echo "assembly accepted a declared but missing codex-exec-server" >&2
          exit 1
        fi
        grep -F 'codex-package: missing required executable:' missing-executor.log
        grep -F '/bin/codex-exec-server' missing-executor.log
        if out="$TMPDIR/nonexecutable-output" ${pkgs.bash}/bin/bash ${nonExecutablePackage.assemblyScript} > nonexecutable.log 2>&1; then
          echo "assembly accepted a nonexecutable codex-exec-server" >&2
          exit 1
        fi
        grep -F 'codex-package: missing required executable:' nonexecutable.log
        grep -F '/bin/codex-exec-server' nonexecutable.log
        if out="$TMPDIR/unsafe-output" ${pkgs.bash}/bin/bash ${unsafeExecutorPackage.assemblyScript} > unsafe.log 2>&1; then
          echo "assembly accepted an unsafe execServer declaration" >&2
          exit 1
        fi
        grep -F 'codex-package: invalid optional executable declaration' unsafe.log
        touch "$out"
      '';
in
pkgs.runCommand "dev-workspace-codex-package"
  {
    passthru = { inherit fixture; };
    exportReferencesGraph = [
      "assembled-closure"
      assembled
    ];
    nativeBuildInputs = [
      pkgs.diffutils
      pkgs.findutils
      pkgs.jq
    ];
  }
  ''
    test -e ${fixture}
    grep -Fx ${codex} assembled-closure
    runtime=${assembled}/libexec/codex
    has_exec_server=false
    has_logs_client=false
    if [ -x ${codex}/libexec/codex/bin/codex-exec-server ]; then
      has_exec_server=true
    fi
    if [ -x ${codex}/libexec/codex/bin/logs_client ]; then
      has_logs_client=true
    fi
    jq -e --arg version ${pkgs.lib.escapeShellArg codex.version} \
      --argjson hasExecServer "$has_exec_server" \
      --argjson hasLogsClient "$has_logs_client" \
      --arg target ${pkgs.lib.escapeShellArg pkgs.stdenv.hostPlatform.rust.rustcTarget} '
      . == ({layoutVersion: 1, version: $version, target: $target, variant: "codex",
        entrypoint: "bin/codex", resourcesDir: "codex-resources", pathDir: "codex-path"}
        + (if $hasExecServer then {execServer: "bin/codex-exec-server"} else {} end)
        + (if $hasLogsClient then {logsClient: "bin/logs_client"} else {} end))
    ' "$runtime/codex-package.json" >/dev/null
    test ${pkgs.lib.escapeShellArg assembled.version} = ${pkgs.lib.escapeShellArg codex.version}
    test -z "$(find "$runtime" -type l -print -quit)"

    executables=(${lib.escapeShellArgs requiredExecutables})
    if [ "$has_logs_client" = true ]; then
      executables+=(logs_client)
    else
      test ! -e "$runtime/bin/logs_client"
      test ! -e ${assembled}/bin/logs_client
    fi
    if [ "$has_exec_server" = true ]; then
      executables+=(codex-exec-server)
    else
      test ! -e "$runtime/bin/codex-exec-server"
      test ! -e ${assembled}/bin/codex-exec-server
    fi
    for executable in "''${executables[@]}"; do
      test -x "$runtime/bin/$executable"
      cmp "$runtime/bin/$executable" ${codex}/libexec/codex/bin/$executable
      test "$(od -An -tx1 -N4 "$runtime/bin/$executable" | tr -d ' \n')" = 7f454c46
    done
    for executable in "''${executables[@]:1}"; do
      test "$(readlink -f ${assembled}/bin/$executable)" = "$runtime/bin/$executable"
    done
    test -x "$runtime/codex-path/rg"
    test -x "$runtime/codex-resources/bwrap"
    cmp "$runtime/codex-path/rg" ${pkgs.ripgrep}/bin/rg
    cmp "$runtime/codex-resources/bwrap" ${pkgs.bubblewrap}/bin/bwrap
    for executable in codex-path/rg codex-resources/bwrap; do
      test "$(od -An -tx1 -N4 "$runtime/$executable" | tr -d ' \n')" = 7f454c46
    done
    test "$(readlink -f ${assembled}/bin/codex)" = ${assembled}/bin/codex
    grep -F "$runtime/bin/codex" ${assembled}/bin/codex
    grep -F ${pkgs.lib.escapeShellArg (pkgs.lib.makeBinPath [ pkgs.bubblewrap ])} ${assembled}/bin/codex
    if grep -F ${pkgs.lib.escapeShellArg (toString codex)} ${assembled}/bin/codex; then
      echo "public launcher still refers to the incomplete input package" >&2
      exit 1
    fi
    for completion in bash-completion/completions/codex.bash fish/vendor_completions.d/codex.fish zsh/site-functions/_codex; do
      test -f ${assembled}/share/$completion
      cmp ${assembled}/share/$completion ${codex}/share/$completion
    done
    export CODEX_HOME="$TMPDIR/codex-home"
    mkdir -m 700 "$CODEX_HOME"
    input_version=$(${codex}/libexec/codex/bin/codex --version)
    output_version=$(${assembled}/bin/codex --version)
    test "$input_version" = "codex-cli ${codex.version}"
    test "$output_version" = "$input_version"
    ${lib.optionalString (lib.versionAtLeast codex.version "0.172.0") ''
      ${codex}/libexec/codex/bin/codex exec-server --help > input-exec-server-help
      ${assembled}/bin/codex exec-server --help > output-exec-server-help
      cmp input-exec-server-help output-exec-server-help
    ''}

    touch "$out"
  ''
