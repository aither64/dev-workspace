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
  new = cfg.new;
  validNew =
    builtins.match "[a-z0-9][a-z0-9-]{0,62}" new.workspaceName != null
    && lib.hasPrefix "/" new.workspaceRoot
    && builtins.match ".*[[:cntrl:]].*" new.workspaceRoot == null
    && lib.all (part: part != "" && part != "." && part != "..") (
      builtins.tail (lib.splitString "/" new.workspaceRoot)
    )
    && lib.any (provider: provider.id == new.gatewayProvider) workspace.codexProviders;
in
{
  options.services.dev-workspaces.snajpagentRuntime = {
    enable = lib.mkEnableOption "the installed snajpagent session host boundary";
    stateRoot = lib.mkOption {
      type = lib.types.str;
      default = "${owner.home}/.local/state/dev-workspaces/snajpagent-runtime-host";
      description = "Workspace-owner storage for launch requests and disk-backed session scratch.";
    };
    new = lib.mkOption {
      default = null;
      type = lib.types.nullOr (
        lib.types.submodule {
          options = {
            workspaceName = lib.mkOption { type = lib.types.str; };
            workspaceRoot = lib.mkOption { type = lib.types.str; };
            gatewayProvider = lib.mkOption { type = lib.types.str; };
            gatewayTextV1 = lib.mkOption {
              type = lib.types.bool;
              default = false;
              description = ''
                Allow a compatible portal to create text-only snajpagent sessions using the
                configured gateway. First select a package whose portal, CLI attach and retained
                inventory readers support both declaration versions. Follow the cutover procedure
                in docs/snajpagent-runtime-host.md before changing this option in either direction.
                On rollback, restore schema 1 before selecting a package that reads only schema 1.
              '';
            };
            gatewayTurns = lib.mkOption {
              type = lib.types.nullOr (
                lib.types.enum [
                  "read"
                  "write"
                ]
              );
              default = null;
              description = ''
                Reserved for paired snajpagent gateway turns. Leave this option at its default,
                null, until the installed portal supports it. Setting it to read or write currently
                blocks snajpagent service admission, CLI attachment and retained inventory checks
                for the matching workspace.
              '';
            };
          };
        }
      );
      description = "Private snajpagent New dependencies for one registered workspace and installed gateway provider.";
    };
  };

  config = lib.mkIf (workspace.enable && cfg.enable) {
    assertions = [
      {
        assertion = new == null || validNew;
        message = "Snajpagent New requires a canonical workspace identity and an explicitly configured gateway provider.";
      }
      {
        assertion = new == null || new.gatewayTurns == null || !new.gatewayTextV1;
        message = "Snajpagent new.gatewayTurns requires new.gatewayTextV1 to be false.";
      }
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
    environment.etc."dev-workspaces/snajpagent-new.json" = lib.mkIf (new != null) {
      mode = "0444";
      text = builtins.toJSON (
        {
          schema =
            if new.gatewayTurns != null then
              3
            else if new.gatewayTextV1 then
              2
            else
              1;
          workspace_name = new.workspaceName;
          workspace_root = new.workspaceRoot;
          gateway_provider = new.gatewayProvider;
          owner_uid = owner.uid;
          owner_home = owner.home;
          state_root = cfg.stateRoot;
          host_helper = "${tools}/bin/workspace-snajpagent-host";
          nix_store = "${config.nix.package}/bin/nix-store";
        }
        // lib.optionalAttrs (new.gatewayTurns == null && new.gatewayTextV1) { gateway_text_v1 = true; }
        // lib.optionalAttrs (new.gatewayTurns != null) { gateway_turns = new.gatewayTurns; }
      );
    };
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
