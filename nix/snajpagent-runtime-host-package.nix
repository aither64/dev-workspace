{
  lib,
  runCommand,
  writeShellScript,
  writeText,
  coreutils,
  ruby,
  systemd,
  ownerUid,
  ownerName,
  ownerHome,
  stateRoot,
  hostState,
  teamAuthority ? null,
}:
let
  configuration = writeText "workspace-snajpagent-host.json" (builtins.toJSON {
    owner_uid = ownerUid;
    state_root = stateRoot;
    host_state = hostState;
    systemctl = "${systemd}/bin/systemctl";
    timeout = "${coreutils}/bin/timeout";
  });
  wrapper =
    mode: extraEnvironment:
    writeShellScript "workspace-snajpagent-${mode}" ''
      exec ${coreutils}/bin/env -i LANG=C.UTF-8 LC_ALL=C.UTF-8 \
        PATH=/run/wrappers/bin:/run/current-system/sw/bin \
        NIX_SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt \
        SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt \
        HOME=${lib.escapeShellArg ownerHome} TMPDIR=/tmp \
        USER=${lib.escapeShellArg ownerName} LOGNAME=${lib.escapeShellArg ownerName} \
        ${extraEnvironment} \
        ${ruby}/bin/ruby ${../libexec/workspace-snajpagent-host.rb} \
        ${configuration} ${mode} "$@"
    '';
  host = wrapper "controller" ''SUDO_UID="''${SUDO_UID-}"'';
  entry = wrapper "entry" ''
    CREDENTIALS_DIRECTORY="''${CREDENTIALS_DIRECTORY-}" INVOCATION_ID="''${INVOCATION_ID-}"'';
  team = if teamAuthority == null then null else writeText "workspace-snajpagent-team-authority.json" (builtins.toJSON teamAuthority);
in
runCommand "workspace-snajpagent-host" { } ''
  install -Dm555 ${host} "$out/bin/workspace-snajpagent-host"
  install -Dm555 ${entry} "$out/bin/workspace-snajpagent-session-entry"${lib.optionalString (team != null) "\ninstall -Dm444 ${team} \"$out/share/dev-workspace/snajpagent-team-authority.json\""}
''
