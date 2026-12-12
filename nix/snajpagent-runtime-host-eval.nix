# Focused source evaluation against the repository's locked nixpkgs.
# nix eval --offline --impure --json --file nix/snajpagent-runtime-host-eval.nix
let
  lock = builtins.fromJSON (builtins.readFile ../flake.lock);
  pin = lock.nodes.nixpkgs.locked;
  nixpkgs = builtins.getFlake "github:${pin.owner}/${pin.repo}/${pin.rev}";
  evaluate =
    extra:
    (nixpkgs.lib.nixosSystem {
      system = "x86_64-linux";
      modules = [
        ./host-module.nix
        ./example-host.nix
        { users.users.developer.uid = 1000; }
        extra
      ];
    }).config;
  disabled = evaluate { };
  enabled = evaluate { services.dev-workspaces.snajpagentRuntime.enable = true; };
  newOptions = {
    workspaceName = "demo";
    workspaceRoot = "/home/developer/workspace/demo";
    gatewayProvider = "fixture-gateway";
  };
  withNew = evaluate {
    services.dev-workspaces = {
      snajpagentRuntime = {
        enable = true;
        new = newOptions;
      };
      codexProviders = [
        {
          id = newOptions.gatewayProvider;
          label = "Fixture gateway";
          baseURL = "http://127.0.0.1:41234/v1";
          tokenFile = "/run/fixture-gateway-key";
        }
      ];
    };
  };
  wrongNew = evaluate {
    services.dev-workspaces.snajpagentRuntime = {
      enable = true;
      new = newOptions;
    };
  };
  invalidRoot = evaluate {
    services.dev-workspaces.snajpagentRuntime = {
      enable = true;
      stateRoot = "/tmp/unsafe";
    };
  };
  withPi = evaluate { services.dev-workspaces.piRuntime.enable = true; };
  withBoth = evaluate {
    services.dev-workspaces.piRuntime.enable = true;
    services.dev-workspaces.snajpagentRuntime.enable = true;
  };
  service = enabled.systemd.services."workspace-snajpagent-session@";
  pi = config: config.systemd.services."workspace-pi-session@".serviceConfig;
  unit = service.serviceConfig;
  grants =
    config:
    builtins.filter (command: nixpkgs.lib.hasSuffix "/bin/workspace-snajpagent-host" command.command)
      (nixpkgs.lib.concatMap (rule: rule.commands) config.security.sudo.extraRules);
  root = "${enabled.users.users.developer.home}/.local/state/dev-workspaces/snajpagent-runtime-host";
  authorityPath = "dev-workspaces/snajpagent-new.json";
  authorityFile = withNew.environment.etc.${authorityPath};
  authority = builtins.fromJSON (builtins.unsafeDiscardStringContext authorityFile.text);
in
assert !(disabled.systemd.services ? "workspace-snajpagent-session@");
assert grants disabled == [ ];
assert !(disabled.environment.etc ? ${authorityPath});
assert !(enabled.environment.etc ? ${authorityPath});
assert authorityFile.mode == "0444" && authority.schema == 1;
assert authority.workspace_name == newOptions.workspaceName && authority.workspace_root == newOptions.workspaceRoot;
assert authority.gateway_provider == newOptions.gatewayProvider && authority.state_root == root;
assert authority.host_helper == builtins.unsafeDiscardStringContext (builtins.head (grants withNew)).command;
assert authority.nix_store == builtins.unsafeDiscardStringContext "${withNew.nix.package}/bin/nix-store";
assert builtins.any (
  item: !item.assertion && nixpkgs.lib.hasPrefix "Snajpagent New requires" item.message
) wrongNew.assertions;
assert builtins.length (grants enabled) == 1;
assert (builtins.head (grants enabled)).options == [ "NOPASSWD" ];
assert pi withPi == pi withBoth;
assert !(enabled.systemd.services ? "workspace-pi-session@");
assert service.wantedBy == [ ] && !service.restartIfChanged;
assert unit.User == "developer" && unit.Group == enabled.users.users.developer.group;
assert unit.Type == "exec" && unit.Slice == "system.slice";
assert !unit.PrivateUsers && !unit.PrivateTmp && unit.PrivateMounts;
assert !unit.Delegate && unit.Restart == "no" && unit.KillMode == "control-group";
assert unit.SendSIGKILL && unit.TimeoutStopSec == "15s";
assert !(unit ? NoNewPrivileges);
assert unit.LoadCredential == "launch.json:/var/lib/dev-workspaces/snajpagent-runtime-host/%i/launch.json";
assert unit.BindPaths == [
  "${root}/instances/%i/tmp:/tmp:norbind"
  "${root}/instances/%i/var-tmp:/var/tmp:norbind"
];
assert builtins.any (
  item: !item.assertion && nixpkgs.lib.hasPrefix "The snajpagent host state root" item.message
) invalidRoot.assertions;
{
  nixpkgs = pin.rev;
  hostPackage = (builtins.head (
    builtins.filter (package: package.name == "workspace-snajpagent-host") enabled.environment.systemPackages
  )).drvPath;
  inherit (unit) User Group BindPaths LoadCredential;
}
