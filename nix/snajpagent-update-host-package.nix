{
  lib,
  runCommand,
  writeShellScript,
  writeText,
  coreutils,
  ruby,
  systemd,
  ownerUid,
  stateRoot,
  workspace,
  incumbentHelper,
  target,
  sources,
}:
let
  # This is installed beside the incumbent. It owns neither its systemd
  # unit nor its startup authority. Keep the application roots separately.
  path = value: builtins.unsafeDiscardStringContext (toString value);
  appPath = value: builtins.match "/nix/store/[a-z0-9]{32}-[^/[:cntrl:]]+" (path value) != null;
  configuration = writeText "workspace-snajpagent-update-policy.json" (builtins.toJSON {
    owner_uid = ownerUid;
    state_root = stateRoot;
    host_state = "/var/lib/dev-workspaces/snajpagent-runtime-host";
    systemctl = "${systemd}/bin/systemctl";
    timeout = "${coreutils}/bin/timeout";
    update_policy = {
      schema = 1;
      inherit workspace;
      incumbent_helper = path incumbentHelper;
      target = path target;
      sources = map path sources;
    };
  });
  helper = writeShellScript "workspace-snajpagent-update-host" ''
    exec ${coreutils}/bin/env -i LANG=C.UTF-8 LC_ALL=C.UTF-8 SUDO_UID="''${SUDO_UID-}" \
      ${ruby}/bin/ruby ${../libexec/workspace-snajpagent-update-host.rb} \
      ${configuration} update-controller "$@"
  '';
in
assert lib.assertMsg (
  ownerUid > 0
  && builtins.match "/nix/store/[a-z0-9]{32}-[^/]+/bin/workspace-snajpagent-host" (path incumbentHelper) != null
  && appPath target
  && sources != [ ] && builtins.length sources <= 32 && lib.unique sources == sources
  && lib.all (source: appPath source && path source != path target) sources
) "a Snajpagent update helper needs an exact incumbent and qualified applications";
runCommand "workspace-snajpagent-update-host" { } ''
  install -Dm555 ${helper} "$out/bin/workspace-snajpagent-update-host"
  install -Dm444 ${configuration} "$out/share/dev-workspace/snajpagent-update-policy.json"
''
