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
  evaluateNew =
    overrides:
    evaluate {
      services.dev-workspaces = {
        snajpagentRuntime = {
          enable = true;
          new = newOptions // overrides;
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
  withNew = evaluateNew { };
  withUpdate = evaluateNew {
    gatewayTurns = "write";
    update = {
      target = "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-target";
      sources = [
        "/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-one"
        "/nix/store/cccccccccccccccccccccccccccccccc-two"
      ];
    };
  };
  updateGrants = config: builtins.filter
    (command: nixpkgs.lib.hasSuffix "/bin/workspace-snajpagent-update-host" command.command)
    (nixpkgs.lib.concatMap (rule: rule.commands) config.security.sudo.extraRules);
  withGatewayDisabled = evaluateNew { gatewayTextV1 = false; };
  withGatewayEnabled = evaluateNew { gatewayTextV1 = true; };
  withNullTurns = evaluateNew { gatewayTurns = null; };
  withLegacyAndNullTurns = evaluateNew {
    gatewayTextV1 = true;
    gatewayTurns = null;
  };
  withReadTurns = evaluateNew { gatewayTurns = "read"; };
  withWriteTurns = evaluateNew { gatewayTurns = "write"; };
  withForkTransfer = evaluateNew {
    gatewayTurns = "write";
    forkTransfer = true;
  };
  withPlanSame = evaluateNew {
    gatewayTurns = "write";
    planSame = true;
  };
  withPlanTransfer = evaluateNew {
    gatewayTurns = "write";
    planTransfer = true;
  };
  invalidPlan = flag: evaluateNew {
    gatewayTurns = "read";
    ${flag} = true;
  };
  selectionMenu = {
    initial = {
      provider = newOptions.gatewayProvider;
      model = "gpt-6";
      effort = "high";
    };
    profiles = [
      {
        provider = newOptions.gatewayProvider;
        models = [
          {
            model = "gpt-6";
            efforts = [ "high" "medium" ];
          }
        ];
      }
      {
        provider = "openai";
        models = [
          {
            model = "gpt-6.1";
            efforts = [ "high" ];
          }
        ];
      }
    ];
  };
  withSelectableTurns = evaluateNew {
    gatewayTurns = "write";
    inherit selectionMenu;
  };
  fallback = daybreak: {
    inherit daybreak;
    model = "gpt-6.1";
    effort = "high";
  };
  withFallback = mode: daybreak: evaluateNew {
    gatewayTurns = mode;
    selectionMenu = selectionMenu // { fallback = fallback daybreak; };
  };
  withOrdinaryFallback = withFallback "read" false;
  withDaybreakFallback = withFallback "write" true;
  withoutSubscription = evaluateNew {
    gatewayTurns = "write";
    selectionMenu = selectionMenu // {
      profiles = [ (builtins.head selectionMenu.profiles) ];
    };
  };
  mixedTurns = mode: evaluateNew {
    gatewayTextV1 = true;
    gatewayTurns = mode;
  };
  invalidTurns = evaluateNew { gatewayTurns = "off"; };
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
  schema1 = {
    schema = 1;
    workspace_name = newOptions.workspaceName;
    workspace_root = newOptions.workspaceRoot;
    gateway_provider = newOptions.gatewayProvider;
    owner_uid = 1000;
    owner_home = withNew.users.users.developer.home;
    state_root = root;
    host_helper = (builtins.head (grants withNew)).command;
    nix_store = "${withNew.nix.package}/bin/nix-store";
  };
  schema2 = schema1 // {
    schema = 2;
    gateway_text_v1 = true;
  };
  schema3 = mode: schema1 // { schema = 3; gateway_turns = mode; };
  authorityMatches =
    config: expected:
    let
      file = config.environment.etc.${authorityPath};
    in
    file.mode == "0444"
    && file.user == "+0"
    && file.group == "+0"
    && file.text == builtins.toJSON expected;
in
assert !(disabled.systemd.services ? "workspace-snajpagent-session@");
assert grants disabled == [ ];
assert updateGrants withWriteTurns == [ ];
assert builtins.length (updateGrants withUpdate) == 1;
assert (builtins.head (updateGrants withUpdate)).options == [ "NOPASSWD" ];
assert grants withUpdate == grants withWriteTurns;
assert authorityMatches withUpdate (schema3 "write");
assert !(disabled.environment.etc ? ${authorityPath});
assert !(enabled.environment.etc ? ${authorityPath});
assert authorityMatches withNew schema1;
assert authorityMatches withGatewayDisabled schema1;
assert authorityMatches withGatewayEnabled schema2;
assert authorityMatches withNullTurns schema1;
assert authorityMatches withLegacyAndNullTurns schema2;
assert authorityMatches withReadTurns (schema3 "read");
assert authorityMatches withWriteTurns (schema3 "write");
assert authorityMatches withForkTransfer ((schema3 "write") // { fork_transfer = true; });
assert authorityMatches withPlanSame ((schema3 "write") // { plan_same = true; });
assert authorityMatches withPlanTransfer ((schema3 "write") // { plan_transfer = true; });
assert builtins.all (
  flag:
  builtins.any (
    item: !item.assertion && item.message == "Snajpagent plan approval requires new.gatewayTurns to be \"write\"."
  ) (invalidPlan flag).assertions
) [ "planSame" "planTransfer" ];
assert authorityMatches withSelectableTurns ((schema3 "write") // { selection_menu = selectionMenu; });
assert authorityMatches withOrdinaryFallback ((schema3 "read") // {
  selection_menu = selectionMenu // { fallback = fallback false; };
});
assert authorityMatches withDaybreakFallback ((schema3 "write") // {
  selection_menu = selectionMenu // { fallback = fallback true; };
});
assert builtins.any (
  item:
  !item.assertion
  && item.message == "Snajpagent new.selectionMenu requires new.gatewayTurns, the gateway followed by the OpenAI subscription, and at least one model and effort per profile."
) withoutSubscription.assertions;
assert builtins.all (
  config:
  grants config == grants withNew
  && config.systemd.services."workspace-snajpagent-session@".serviceConfig == unit
) [ withReadTurns withWriteTurns ];
assert builtins.all (
  mode:
  builtins.any (
    item: !item.assertion && item.message == "Snajpagent new.gatewayTurns requires new.gatewayTextV1 to be false."
  ) (mixedTurns mode).assertions
) [ "read" "write" ];
assert !(builtins.tryEval (builtins.deepSeq invalidTurns.environment.etc.${authorityPath}.text true)).success;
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
  selectionDeclarations = map (config: config.environment.etc.${authorityPath}.text) [
    withSelectableTurns
    withOrdinaryFallback
    withDaybreakFallback
  ];
  hostPackage = (builtins.head (
    builtins.filter (package: package.name == "workspace-snajpagent-host") enabled.environment.systemPackages
  )).drvPath;
  inherit (unit) User Group BindPaths LoadCredential;
}
