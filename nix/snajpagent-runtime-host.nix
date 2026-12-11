{
  config,
  lib,
  pkgs,
  ...
}:
let
  workspace = config.services.dev-workspaces;
  cfg = workspace.snajpagentRuntime;
  owner = config.users.users.${workspace.owner};
  hostState = "/var/lib/dev-workspaces/snajpagent-runtime-host";
  tools = pkgs.callPackage ./snajpagent-runtime-host-package.nix {
    inherit hostState;
    inherit (cfg) stateRoot;
    ownerUid = owner.uid;
    ownerHome = owner.home;
    ownerName = workspace.owner;
  };
  validStateRoot =
    lib.hasPrefix "/" cfg.stateRoot
    && builtins.match ".*[[:space:]%:\"].*" cfg.stateRoot == null
    && !lib.hasInfix "\\" cfg.stateRoot
    && lib.all (part: part != "" && part != "." && part != "..") (
      builtins.tail (lib.splitString "/" cfg.stateRoot)
    )
    && lib.all (dir: cfg.stateRoot != dir && !lib.hasPrefix "${dir}/" cfg.stateRoot) [
      "/tmp"
      "/var/tmp"
      hostState
    ];
in
{
  options.services.dev-workspaces.snajpagentRuntime = {
    enable = lib.mkEnableOption "the installed snajpagent session host boundary";
    stateRoot = lib.mkOption {
      type = lib.types.str;
      default = "${owner.home}/.local/state/dev-workspaces/snajpagent-runtime-host";
      description = "Workspace-owner storage for launch requests and disk-backed session scratch.";
    };
  };

  config = lib.mkIf (workspace.enable && cfg.enable) {
    assertions = [
      {
        assertion = owner.uid != null && owner.uid > 0;
        message = "The snajpagent host runtime requires a configured non-root owner UID.";
      }
      {
        assertion = validStateRoot;
        message = "The snajpagent host state root must be a normalized absolute path outside temporary and host-controlled state.";
      }
    ];

    environment.systemPackages = [ tools ];
    systemd.tmpfiles.rules = [ "d ${hostState} 0700 root root -" ];
    security.sudo.extraRules = [
      {
        users = [ workspace.owner ];
        runAs = "root";
        commands = [
          {
            command = "${tools}/bin/workspace-snajpagent-host";
            options = [ "NOPASSWD" ];
          }
        ];
      }
    ];

    systemd.services."workspace-snajpagent-session@" = {
      description = "Snajpagent development session %i";
      restartIfChanged = false;
      serviceConfig = {
        User = workspace.owner;
        Group = owner.group;
        WorkingDirectory = owner.home;
        Type = "exec";
        Slice = "system.slice";
        ExecStart = "${tools}/bin/workspace-snajpagent-session-entry %i";
        LoadCredential = "launch.json:${hostState}/%i/launch.json";
        UMask = "0077";
        PrivateUsers = false;
        PrivateMounts = true;
        PrivateTmp = false;
        BindPaths = [
          "${cfg.stateRoot}/instances/%i/tmp:/tmp:norbind"
          "${cfg.stateRoot}/instances/%i/var-tmp:/var/tmp:norbind"
        ];
        Restart = "no";
        KillMode = "control-group";
        SendSIGKILL = true;
        TimeoutStopSec = "15s";
        Delegate = false;
      };
    };
  };
}
