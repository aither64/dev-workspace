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
    teamAuthority =
      if new == null || new.teamAuthority == null then null
      else { schema = 1; } // new.teamAuthority;
  };
  update = if new == null then null else new.update;
  updateTools = pkgs.callPackage ./snajpagent-update-host-package.nix {
    inherit (cfg) stateRoot;
    inherit (update) sources target;
    ownerUid = owner.uid;
    workspace = new.workspaceRoot;
    incumbentHelper = "${tools}/bin/workspace-snajpagent-host";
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
  validSelectionMenu =
    new.selectionMenu == null
    || (
      new.gatewayTurns != null
      && lib.length new.selectionMenu.profiles == 2
      && (builtins.head new.selectionMenu.profiles).provider == new.gatewayProvider
      && (builtins.elemAt new.selectionMenu.profiles 1).provider == "openai"
      && lib.any (profile: profile.provider == new.selectionMenu.initial.provider) new.selectionMenu.profiles
      && lib.all (
        profile:
        profile.models != [ ] && lib.all (model: model.efforts != [ ]) profile.models
      ) new.selectionMenu.profiles
    );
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
            update = lib.mkOption {
              default = null;
              description = "Authorize the detached Update helper for exact application paths, rooted by the serving profile.";
              type = lib.types.nullOr (lib.types.submodule {
                options = {
                  target = lib.mkOption { type = lib.types.str; };
                  sources = lib.mkOption { type = lib.types.listOf lib.types.str; };
                };
              });
            };
            teamAuthority = lib.mkOption {
              default = null;
              type = lib.types.nullOr (lib.types.submodule {
                options = {
                  registry = lib.mkOption {
                    type = lib.types.str;
                    default = "${owner.home}/.config/dev-workspaces/registry.json";
                  };
                  user_state_root = lib.mkOption {
                    type = lib.types.str;
                    default = "${owner.home}/.local/state/dev-workspaces";
                  };
                  host_profile = lib.mkOption {
                    type = lib.types.str;
                    default = "${owner.home}/.local/state/dev-workspaces/profile";
                  };
                  authority_dir = lib.mkOption {
                    type = lib.types.str;
                    default = "/run/user/${toString owner.uid}/dev-workspaces/${new.workspaceName}/authority";
                  };
                };
              });
              description = "Installed Team paths matching the workspace registration and portal invocation.";
            };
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
                Select read or write for an installed app and native executable that passed the
                paired gateway checks. Older readers refuse this declaration. Keep the default
                until both the host and the user profile select compatible packages.
              '';
            };
            forkTransfer = lib.mkOption {
              type = lib.types.bool;
              default = false;
              description = ''
                Allow an authorized user to copy one verified exchange into a new managed session.
                The child starts idle. Requires new.gatewayTurns set to "write".
              '';
            };
            attachmentUpload = lib.mkEnableOption "allow files in new managed sessions and messages";
            attachmentRecovery = lib.mkEnableOption "allow recovery of attachment claims from original managed receipts";
            attachmentDownload = lib.mkEnableOption "allow downloading files referenced by protected managed history";
            goalField = lib.mkEnableOption "allow reading the complete original objective of a managed goal";
            goalWrite = lib.mkEnableOption "allow edits to the managed goal directory";
            goalPolicy = lib.mkEnableOption "allow authorized operators to manage automatic goal continuation";
            planSame = lib.mkOption {
              type = lib.types.bool;
              default = false;
              description = ''
                Allow an authorized operator to approve the latest verified plan in its
                original managed session. Requires new.gatewayTurns set to "write".
              '';
            };
            planTransfer = lib.mkOption {
              type = lib.types.bool;
              default = false;
              description = ''
                Allow an authorized operator to approve the latest verified plan in a
                new managed session. Requires new.gatewayTurns set to "write".
              '';
            };
            selectionMenu = lib.mkOption {
              type = lib.types.nullOr (
                lib.types.submodule {
                  options = {
                    initial = lib.mkOption {
                      type = lib.types.submodule {
                        options = {
                          provider = lib.mkOption { type = lib.types.str; };
                          model = lib.mkOption { type = lib.types.str; };
                          effort = lib.mkOption { type = lib.types.str; };
                        };
                      };
                    };
                    profiles = lib.mkOption {
                      type = lib.types.listOf (
                        lib.types.submodule {
                          options = {
                            provider = lib.mkOption { type = lib.types.str; };
                            models = lib.mkOption {
                              type = lib.types.listOf (
                                lib.types.submodule {
                                  options = {
                                    model = lib.mkOption { type = lib.types.str; };
                                    efforts = lib.mkOption { type = lib.types.listOf lib.types.str; };
                                  };
                                }
                              );
                            };
                          };
                        }
                      );
                    };
                    fallback = lib.mkOption {
                      default = null;
                      type = lib.types.nullOr (
                        lib.types.submodule {
                          options = {
                            model = lib.mkOption { type = lib.types.str; };
                            effort = lib.mkOption { type = lib.types.str; };
                            daybreak = lib.mkOption {
                              type = lib.types.bool;
                              default = false;
                            };
                          };
                        }
                      );
                    };
                  };
                }
              );
              default = null;
              description = ''
                Providers, models and reasoning efforts available in new managed sessions.
                List the gateway first and the OpenAI subscription second. Leave this option
                unset to keep the launch configuration unchanged and provider switching disabled.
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
        assertion = new == null || !new.forkTransfer || new.gatewayTurns == "write";
        message = "Snajpagent new.forkTransfer requires new.gatewayTurns to be \"write\".";
      }
      {
        assertion = new == null || !(new.attachmentUpload || new.goalWrite || new.goalPolicy) || new.gatewayTurns == "write";
        message = "Snajpagent attachment upload, goal writes and automatic goal policy require new.gatewayTurns to be \"write\".";
      }
      {
        assertion = new == null || !(new.attachmentRecovery || new.attachmentDownload || new.goalField) || new.gatewayTurns != null;
        message = "Snajpagent attachment recovery, downloads and access to complete goal text require new.gatewayTurns to be set.";
      }
      {
        assertion = new == null || (!new.planSame && !new.planTransfer) || new.gatewayTurns == "write";
        message = "Snajpagent plan approval requires new.gatewayTurns to be \"write\".";
      }
      {
        assertion = new == null || validSelectionMenu;
        message = "Snajpagent new.selectionMenu requires new.gatewayTurns, the gateway followed by the OpenAI subscription, and at least one model and effort per profile.";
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
        // lib.optionalAttrs new.forkTransfer { fork_transfer = true; }
        // lib.optionalAttrs new.attachmentUpload { attachment_upload = true; }
        // lib.optionalAttrs new.attachmentRecovery { attachment_recovery = true; }
        // lib.optionalAttrs new.attachmentDownload { attachment_download = true; }
        // lib.optionalAttrs new.goalField { goal_field = true; }
        // lib.optionalAttrs new.goalWrite { goal_write = true; }
        // lib.optionalAttrs new.goalPolicy { goal_policy = true; }
        // lib.optionalAttrs new.planSame { plan_same = true; }
        // lib.optionalAttrs new.planTransfer { plan_transfer = true; }
        // lib.optionalAttrs (new.selectionMenu != null) {
          selection_menu = {
            initial = new.selectionMenu.initial;
            profiles = map (profile: {
              inherit (profile) provider;
              models = map (model: {
                inherit (model) model efforts;
              }) profile.models;
            }) new.selectionMenu.profiles;
          } // lib.optionalAttrs (new.selectionMenu.fallback != null) {
            fallback = new.selectionMenu.fallback;
          };
        }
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
        ] ++ lib.optional (update != null) {
          command = "${updateTools}/bin/workspace-snajpagent-update-host";
          options = [ "NOPASSWD" ];
        };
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
