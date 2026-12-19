{ pkgs, self, mkPackage, checkedPackage, rubyCheckSet }:
let
  inherit (pkgs) lib;
  system = pkgs.stdenv.hostPlatform.system;
  package = self.packages.${system}.default;
  shell = self.devShells.${system}.default;
  assets = pkgs.callPackage ../review-ui.nix { };
  checkedAssets = assets.override { doCheck = true; };
  # String contexts are the evaluated derivation's direct input references.
  references = value: builtins.getContext (builtins.toJSON value.drvAttrs);
  hasInput = value: input: builtins.hasAttr (builtins.unsafeDiscardStringContext input.drvPath) (references value);
  rubyChecks = builtins.attrValues rubyCheckSet.checks ++ [ rubyCheckSet.all rubyCheckSet.essential ];
  testOutputs = rubyChecks ++ [ checkedPackage checkedAssets ];
  noTestInputs = value: builtins.all (input: !(hasInput value input)) testOutputs;
  composed = (mkPackage {
    inherit pkgs;
    extensions.commands.example = "${pkgs.hello}/bin/hello";
    piProviderConfig = { schema = 1; catalog = { }; default = { }; };
  }).overrideAttrs (old: { postInstall = old.postInstall + "\n# downstream installation\n"; });
  checkedComposed = composed.override { doCheck = true; };
  native = self.packages.${system}.snajpagent;
  managed = self.lib.mkPackageWithSnajpagent pkgs.hello { inherit pkgs; };
  managedWith = package: options: self.lib.mkPackageWithSnajpagent package ({ inherit pkgs; } // options);
  attach = package: revision: managedWith package {
    snajpagentTerminalAttachRevision = revision;
  };
  enroll = package: revision: managedWith package {
    snajpagentCodexEnrollmentRevision = revision;
  };
  managedNew = package: revision: managedWith package {
    snajpagentManagedNewRevision = revision;
  };
  attachOnly = attach native native.sourceRevision;
  enrollmentOnly = enroll native native.sourceRevision;
  combined = revision: managedWith native {
    snajpagentTerminalAttachRevision = native.sourceRevision;
    snajpagentCodexEnrollmentRevision = revision;
  };
  both = combined native.sourceRevision;
  newOnly = managedNew native native.sourceRevision;
  withNew = options: managedWith native ({
    snajpagentManagedNewRevision = native.sourceRevision;
  } // options);
  attachAndNew = withNew { snajpagentTerminalAttachRevision = native.sourceRevision; };
  enrollmentAndNew = withNew { snajpagentCodexEnrollmentRevision = native.sourceRevision; };
  allThree = withNew {
    snajpagentTerminalAttachRevision = native.sourceRevision;
    snajpagentCodexEnrollmentRevision = native.sourceRevision;
  };
  turns = package: newRevision: turnsRevision: managedWith package {
    snajpagentManagedNewRevision = newRevision;
    snajpagentGatewayTurnsRevision = turnsRevision;
  };
  withTurns = turns native native.sourceRevision native.sourceRevision;
  managedSession = package: revision: managedWith package {
    snajpagentManagedSessionRevision = revision;
  };
  withManagedSession = managedSession native native.sourceRevision;
  withNativeTeam = withManagedSession.override {
    snajpagentNativeTeamRevision = native.sourceRevision;
  };
  withNativeTeamGoals = withNativeTeam.override {
    snajpagentNativeTeamGoalsRevision = native.sourceRevision;
  };
  nativeTeamMarker = "snajpagent-native-team.json";
  nativeTeamProbe = "tests/test_managed_team_irc.py";
  nativeTeamTestStoreSHA256 = ({
    "4b807ecf82496e2460489300ac34350e788a5008" = "b29494c7be66bdc10f0b9fea32ed75f1b3272cc9e895da56479678524abc44d4";
    "80ab8c2930d75b7ae40be18dd1e0aeaf15aa491e" = "495c76a62f8ee980f056dc65d97757000a5605818cb7b380fad17ef6660c9358";
  }).${native.sourceRevision} or null;
  stagesNativeTeamTestStore = directory: script:
    if nativeTeamTestStoreSHA256 == null then
      !(lib.hasInfix ''"${directory}/tests/test_store"'' script)
    else
      lib.hasInfix "'${nativeTeamTestStoreSHA256}'" script
      && lib.hasInfix "sha256sum --check" script
      && lib.hasInfix ''cp -R "$team_fixture_root/tests/." "${directory}/tests/"'' script
      && lib.hasInfix ''"${directory}/tests/test_store"'' script
      && lib.hasInfix ''team_fixture_root="${directory}"'' script;
  hasNativeTeamProof = package:
    let segments = lib.splitString nativeTeamProbe package.postFixup;
    in builtins.length segments == 2
      && lib.hasInfix "snajpagent-managed-session.json" (builtins.head segments)
      && lib.hasInfix ''"$out/bin/snajpagent"'' (lib.last segments)
      && lib.hasInfix "install -Dm444" (lib.last segments)
      && lib.hasInfix nativeTeamMarker (lib.last segments);
  nativeTeamGoalsMarker = "snajpagent-native-team-goals.json";
  hasNativeTeamGoalsProof = package:
    let
      installedBinary = builtins.unsafeDiscardStringContext "${native}/bin/snajpagent";
      fixtureRoot = builtins.unsafeDiscardStringContext (toString native.src);
      stages = lib.splitString ''"$team_fixture_root/${nativeTeamProbe}" "$out/bin/snajpagent" goals'' package.postFixup;
      goalsPreparation = lib.splitString "goals_tmp=" (builtins.head stages);
    in builtins.length stages == 2
      && lib.hasInfix ''test -f "$out/share/dev-workspace/${nativeTeamMarker}"'' (builtins.head stages)
      && lib.hasInfix ''test "$(readlink "$out/bin/snajpagent")" = ${installedBinary}'' (builtins.head stages)
      && builtins.length goalsPreparation == 2
      && lib.hasInfix "team_fixture_root=${lib.escapeShellArg fixtureRoot}" (lib.last goalsPreparation)
      && stagesNativeTeamTestStore "$goals_tmp" (lib.last goalsPreparation)
      && lib.hasInfix ''grep -Fxq 'managed Team goal policy package proof passed' "$goals_tmp/proof.log"'' (lib.last stages)
      && lib.hasInfix '' '{"schema":1,"native_team_goals_contract":1}' >"$goals_tmp/marker.json"'' (lib.last stages)
      && lib.hasInfix ''install -Dm444 "$goals_tmp/marker.json" "$out/share/dev-workspace/${nativeTeamGoalsMarker}"'' (lib.last stages);
  nativeTeamFallbackMarker = "snajpagent-native-team-fallback.json";
  nativeTeamFallbackProbe = "tests/test_managed_team_fallback.py";
  fileContinuityProofs = {
    "013582ae032b62ecdecdeb9f47a594e400010930" = "206153dfdad41c803852b7dcf0fe5461da56433d971ee32c308a40ac49a3c1da";
    "818e80c62557afc49fe7a10dd914990f54c2e908" = "40f4f8207e5384ea2327300bc33e623002e89494d3b0f430f4c2d83c43229ef7";
    "f8710c27fc7670f363ef8105ebdccbb4d3d69639" = "5a1c448ffb345ddd3b7984a140972736d285e87aa41a3d1973fc7da43d8b2562";
    "46b7c8b5d6d39e5191d648dd3e0067c010bfdfef" = "06c58e26a80d2067527d1ceda54b95c8a7482a256ca9efee22bc587dff16f629";
    "4b807ecf82496e2460489300ac34350e788a5008" = "cd26f2132c86ad9e2fe5d3990483a91d0b6b350b01f983413a9a05c5e527e537";
    "80ab8c2930d75b7ae40be18dd1e0aeaf15aa491e" = "576f4bf307bae53acd06040f8fd381dfc4bd025eeacac94f56d4d09a8932dbc3";
  };
  fileContinuitySHA256 = fileContinuityProofs.${native.sourceRevision} or null;
  nativeDirectProofs = fileContinuityProofs // {
    "3fd5bbef2f160f4ef6cde9072206de9b4bc63056" = "56fbe69519c300297319b99ddcb495318be8bd43087df15e8508ad93b7e520cf";
  };
  nativeDirectSHA256 = nativeDirectProofs.${native.sourceRevision} or null;
  nativeTeamFallbackSHA256 = (nativeDirectProofs // {
    "2b177b849d910b9a2857a747448f402af13d73de" = "01ed3d0b531221ce4728c510bfaa6357c6fc82f254b3fa2a8a59064b53a3a5b3";
  }).${native.sourceRevision} or null;
  hasNativeTeamFallbackProof = package:
    let
      installedBinary = builtins.unsafeDiscardStringContext "${native}/bin/snajpagent";
      lockedFixture = builtins.unsafeDiscardStringContext "${native.src}/${nativeTeamFallbackProbe}";
      fixture = lib.splitString
        "test -f ${lib.escapeShellArg lockedFixture}" package.postFixup;
      marker = lib.splitString nativeTeamFallbackMarker (lib.last fixture);
    in builtins.length fixture == 2
      && builtins.length marker == 2
      && lib.hasInfix nativeTeamMarker (builtins.head fixture)
      && lib.hasInfix ''test "$(readlink "$out/bin/snajpagent")" = ${installedBinary}'' (builtins.head fixture)
      && lib.hasInfix '' '${nativeTeamFallbackSHA256}' "$out/bin/snajpagent" |'' (builtins.head marker)
      && lib.hasInfix "sha256sum --check" (builtins.head marker)
      && lib.hasInfix '' '{"schema":1,"native_team_fallback_contract":1}' >"$fallback_marker"'' (lib.last marker)
      && lib.hasInfix ''chmod 0444 "$fallback_marker"'' (lib.last marker);
  nativeDirectMarker = "snajpagent-native-direct.json";
  withNativeDirect = withManagedSession.override {
    snajpagentNativeDirectRevision = native.sourceRevision;
  };
  withNativeTeamGoalsAndDirect = withNativeTeamGoals.override {
    snajpagentNativeDirectRevision = native.sourceRevision;
  };
  hasNativeDirectProof = package:
    let
      installedBinary = builtins.unsafeDiscardStringContext "${native}/bin/snajpagent";
      lockedFixture = builtins.unsafeDiscardStringContext "${native.src}/${nativeTeamFallbackProbe}";
      stages = lib.splitString nativeDirectMarker package.postFixup;
    in builtins.length stages == 2
      && lib.hasInfix ''test -f "$out/share/dev-workspace/snajpagent-managed-session.json"'' (builtins.head stages)
      && lib.hasInfix ''test "$(readlink "$out/bin/snajpagent")" = ${installedBinary}'' (builtins.head stages)
      && lib.hasInfix "test -f ${lib.escapeShellArg lockedFixture}" (builtins.head stages)
      && lib.hasInfix '' '${nativeDirectSHA256}' "$out/bin/snajpagent" |'' (builtins.head stages)
      && lib.hasInfix "sha256sum --check" (builtins.head stages)
      && lib.hasInfix '' '{"schema":1,"native_direct_contract":1}' >"$direct_marker"'' (lib.last stages)
      && lib.hasInfix ''chmod 0444 "$direct_marker"'' (lib.last stages);
  nativeFileContinuityMarker = "snajpagent-native-file-continuity.json";
  hasNativeFileContinuityProof = package:
    let
      installedBinary = builtins.unsafeDiscardStringContext "${native}/bin/snajpagent";
      stages = lib.splitString nativeFileContinuityMarker package.postFixup;
    in builtins.length stages == 2
      && lib.hasInfix ''test -f "$out/share/dev-workspace/snajpagent-managed-session.json"'' (builtins.head stages)
      && lib.hasInfix ''test "$(readlink "$out/bin/snajpagent")" = ${installedBinary}'' (builtins.head stages)
      && lib.hasInfix '' '${fileContinuitySHA256}' "$out/bin/snajpagent" |'' (builtins.head stages)
      && lib.hasInfix "sha256sum --check" (builtins.head stages)
      && lib.hasInfix '' '{"schema":1,"native_file_continuity_contract":1}' >"$marker"'' (lib.last stages)
      && lib.hasInfix ''chmod 0444 "$marker"'' (lib.last stages);
  wholeForkSHA256 = if builtins.elem native.sourceRevision [
    "4b807ecf82496e2460489300ac34350e788a5008"
    "80ab8c2930d75b7ae40be18dd1e0aeaf15aa491e"
  ]
    then fileContinuitySHA256 else null;
  wholeForkMarker = "snajpagent-native-whole-fork.json";
  wholeForkDirectV1Marker = "snajpagent-native-whole-fork-direct-v1.json";
  hasWholeForkProof = package:
    let
      installedBinary = builtins.unsafeDiscardStringContext "${native}/bin/snajpagent";
      stages = lib.splitString wholeForkMarker package.postFixup;
    in builtins.length stages == 2
      && lib.hasInfix ''test -f "$out/share/dev-workspace/snajpagent-managed-session.json"'' (builtins.head stages)
      && lib.hasInfix ''test "$(readlink "$out/bin/snajpagent")" = ${installedBinary}'' (builtins.head stages)
      && lib.hasInfix '' '${wholeForkSHA256}' "$out/bin/snajpagent" |'' (builtins.head stages)
      && lib.hasInfix "sha256sum --check" (builtins.head stages)
      && lib.hasInfix '' '{"schema":1,"native_whole_fork_contract":3}' >"$marker"'' (lib.last stages)
      && lib.hasInfix ''chmod 0444 "$marker"'' (lib.last stages);
  downstreamManagedSession = package.override {
    snajpagentPackage = native;
    snajpagentManagedSessionRevision = native.sourceRevision;
  };
  rejects = package: !(builtins.tryEval package.drvPath).success;
  wrongRevision = lib.concatStrings (lib.replicate 40 "0");
  mismatchedNative = pkgs.hello // { inherit (native) sourceRevision; };
  hasAttachProbe = package: lib.hasInfix "snajpagent-terminal-attach.json" package.postFixup
    || lib.hasInfix "test_session_attach_fd.py" package.postFixup;
  hasEnrollmentMarker = package: lib.hasInfix "snajpagent-codex-enrollment.json" package.postFixup;
  hasEnrollmentProbe = package: lib.hasInfix "--internal-codex-enrollment-v1" package.postFixup;
  hasNewMarker = package: lib.hasInfix "snajpagent-managed-new.json" package.postFixup;
  hasNewProbe = package: lib.hasInfix "snajpagent-managed-new.py" package.postFixup;
  hasProtectedPageCheck = package:
    lib.hasInfix "-tags snajpagent_managed_new_package -c" (package.postBuild or "")
    && lib.hasInfix "-test.run='^TestManagedNewPackageProtectedPage$'" package.postFixup
    && lib.hasInfix "grep -Fxq 'managed New protected page package proof passed'" package.postFixup;
  turnsMarker = "snajpagent-gateway-turns.json";
  turnsTest = "-test.run='^TestManagedNewPackageGatewayTurns$'";
  turnsCompletion = "grep -Fxq 'gateway turns package proof passed'";
  hasTurnsProof = package:
    let segments = lib.splitString turnsCompletion package.postFixup;
    in builtins.length segments == 2
      && lib.hasInfix turnsTest (builtins.head segments)
      && lib.hasInfix "snajpagent-managed-new.json" (builtins.head segments)
      && lib.hasInfix "install -Dm444" (lib.last segments)
      && lib.hasInfix turnsMarker (lib.last segments);
  sessionMarker = "snajpagent-managed-session.json";
  sessionTest = "-test.run='^TestManagedSessionPackage$'";
  sessionCompletion = "grep -Fxq 'managed session package proof passed'";
  hasManagedSessionProof = package:
    let segments = lib.splitString sessionCompletion package.postFixup;
    in builtins.length segments == 2
      && lib.hasInfix sessionTest (builtins.head segments)
      && lib.hasInfix "install -Dm444" (lib.last segments)
      && lib.hasInfix sessionMarker (lib.last segments)
      && !(lib.hasInfix sessionMarker package.postInstall);
  nativeLink = builtins.unsafeDiscardStringContext "${native}/bin/snajpagent";
  usesFixedNativeLink = package:
    lib.hasInfix "ln -s ${nativeLink}" package.postInstall
    && lib.hasInfix ''test "$(readlink "$out/bin/snajpagent")" = ${nativeLink}'' package.postFixup;
  checkNames = builtins.attrNames self.checks.${system};
  essentialNames = [
    "package" "ruby-essential-verification" "package-check-separation"
    "codex-package" "pi-worker" "pi-runtime-host-unit" "pi-runtime-host-environment"
    "ruby-source-filter" "host-module" "host-auth-benchmark" "host-package-contract" "generic-source"
  ];
  compositionNames = [ "ruby-verification" "extension-catalog" "agent-team-catalog" "user-namespace" ];
  hostNames = [ "host-module-idempotency" "session-recovery-boot" "pi-runtime-host" ];
  essentialShards = [
    "ruby-workspace_host-0" "ruby-coordination_claims-0" "ruby-machine_identity-0"
    "ruby-coordination_admission-0" "ruby-integration_certification-0"
  ];
  shardNames = builtins.attrNames rubyCheckSet.checks;
  aggregateCovers = aggregate: names:
    lib.hasInfix "check_ruby_shards.py" aggregate.buildCommand
    && builtins.filter (name: hasInput aggregate rubyCheckSet.checks.${name}) shardNames
      == builtins.filter (name: builtins.elem name names) shardNames
    && builtins.all (name:
      builtins.length (lib.splitString (builtins.unsafeDiscardStringContext "${rubyCheckSet.checks.${name}}/timings.json") aggregate.buildCommand) == 2
    ) names;
  workflow = builtins.readFile ../../.github/workflows/check.yml;
  # Inspect literal installables from the actual job, not a parallel CI list.
  jobSection = name:
    let sections = lib.splitString "\n  ${name}:\n" workflow;
    in assert builtins.length sections == 2;
      builtins.head (builtins.split "\n  [[:alnum:]_-]+:\n" (lib.last sections));
  installables = section: builtins.filter (lib.hasPrefix ".#")
    (lib.concatMap (lib.splitString " ") (lib.splitString "\n" section));
  targets = names: map (name: ".#checks.${system}.${name}") names;
  buildCount = section: lib.count (lib.hasInfix "nix build ") (lib.splitString "\n" section);
  cachedNative = [ ".#codex-native" ];
  nativePreflight = "run: >-\n          nix build --no-link --print-build-logs --no-write-lock-file\n          --max-jobs 0 --builders '' --option fallback false\n          --option allow-import-from-derivation false .#codex-native";
  fast = jobSection "fast";
  extended = jobSection "extended";
  archive = jobSection "archive";
  host = jobSection "host";
  creation = jobSection "creation";
  dispatchOnly = section: lib.hasInfix "\n    if: github.event_name == 'workflow_dispatch'\n" section;
in
assert builtins.all (name: self.packages.${system}.${name}.doCheck == false) [
  "default" "dev-workspace" "workspace-host" "workspace-portal"
];
assert builtins.isFunction self.lib.mkPackageWithSnajpagent;
assert !(self.packages.${system} ? snajpagent-candidate);
assert (self.lib.mkPackageWithSnajpagent null { inherit pkgs; }).drvPath == package.drvPath;
assert !(lib.hasInfix "/bin/snajpagent" package.postInstall)
  && !(lib.hasInfix "snajpagent-runtime.json" package.postInstall);
assert !(hasAttachProbe package) && !(hasAttachProbe managed) && !(hasInput managed native);
assert (enroll pkgs.hello null).drvPath == managed.drvPath;
assert builtins.all (candidate: !(hasEnrollmentMarker candidate || hasEnrollmentProbe candidate))
  [ package managed attachOnly ];
assert hasAttachProbe attachOnly && !(hasAttachProbe enrollmentOnly);
assert hasAttachProbe both;
assert builtins.all (candidate: hasEnrollmentMarker candidate && hasEnrollmentProbe candidate)
  [ enrollmentOnly both ];
assert builtins.all (candidate: !candidate.doCheck && usesFixedNativeLink candidate && hasInput candidate native)
  [ attachOnly enrollmentOnly both ];
assert rejects (attach null native.sourceRevision);
assert rejects (attach native "wrong-revision");
assert rejects (attach native wrongRevision);
assert rejects (attach mismatchedNative native.sourceRevision);
assert rejects (attachOnly.override { snajpagentPackage = pkgs.hello; });
assert rejects (enroll null native.sourceRevision);
assert rejects (enroll native "wrong-revision");
assert rejects (enroll native wrongRevision);
assert rejects (enroll mismatchedNative native.sourceRevision);
assert rejects (combined wrongRevision);
assert rejects (enrollmentOnly.override { snajpagentPackage = pkgs.hello; });
assert rejects (enrollmentOnly.override { snajpagentPackage = native // { inherit (pkgs.hello) outPath; }; });
assert rejects (both.override { snajpagentPackage = null; });
assert (managedNew null null).drvPath == package.drvPath;
assert (managedNew pkgs.hello null).drvPath == managed.drvPath;
assert builtins.all (candidate:
  !(hasNewMarker candidate || hasNewProbe candidate || lib.hasInfix "snajpagent-managed-new-probe" (candidate.postBuild or ""))
)
  [ package managed attachOnly enrollmentOnly both ];
assert builtins.all (candidate:
  hasNewMarker candidate && hasNewProbe candidate && hasProtectedPageCheck candidate
  && !candidate.doCheck && usesFixedNativeLink candidate && hasInput candidate native
) [ newOnly attachAndNew enrollmentAndNew allThree ];
assert builtins.all hasAttachProbe [ attachAndNew allThree ];
assert builtins.all (candidate: !(hasAttachProbe candidate)) [ newOnly enrollmentAndNew ];
assert builtins.all (candidate: hasEnrollmentMarker candidate && hasEnrollmentProbe candidate)
  [ enrollmentAndNew allThree ];
assert builtins.all (candidate: !(hasEnrollmentMarker candidate || hasEnrollmentProbe candidate))
  [ newOnly attachAndNew ];
assert rejects (managedNew null native.sourceRevision);
assert rejects (managedNew native "wrong-revision");
assert rejects (managedNew native wrongRevision);
assert rejects (managedNew mismatchedNative native.sourceRevision);
assert rejects (newOnly.override { snajpagentPackage = pkgs.hello; });
assert rejects (newOnly.override { snajpagentPackage = native // { inherit (pkgs.hello) outPath; }; });
assert rejects (allThree.override { snajpagentPackage = null; });
assert rejects (withNew {
  snajpagentManagedNewRevision = wrongRevision;
  snajpagentTerminalAttachRevision = native.sourceRevision;
  snajpagentCodexEnrollmentRevision = native.sourceRevision;
});
assert builtins.all (candidate:
  !(lib.hasInfix turnsMarker candidate.postInstall || lib.hasInfix turnsMarker candidate.postFixup
    || lib.hasInfix turnsTest candidate.postFixup)
) [ package managed attachOnly enrollmentOnly both newOnly attachAndNew enrollmentAndNew allThree ];
assert (turns native native.sourceRevision null).drvPath == newOnly.drvPath;
assert hasTurnsProof withTurns && !withTurns.doCheck
  && hasNewProbe withTurns && hasNewMarker withTurns && hasProtectedPageCheck withTurns
  && usesFixedNativeLink withTurns && hasInput withTurns native && noTestInputs withTurns
  && !(hasAttachProbe withTurns || hasEnrollmentProbe withTurns || hasEnrollmentMarker withTurns)
  && !(lib.hasInfix turnsMarker withTurns.postInstall);
assert rejects (turns native null native.sourceRevision);
assert rejects (turns native native.sourceRevision "wrong-revision");
assert rejects (turns native native.sourceRevision wrongRevision);
assert rejects (turns native wrongRevision native.sourceRevision);
assert rejects (turns mismatchedNative native.sourceRevision native.sourceRevision);
assert rejects (withTurns.override { snajpagentPackage = native // { inherit (pkgs.hello) outPath; }; });
assert (managedSession null null).drvPath == package.drvPath;
assert (managedSession native null).drvPath == (managedWith native { }).drvPath;
assert downstreamManagedSession.drvPath == withManagedSession.drvPath;
assert !(lib.hasInfix sessionMarker withTurns.postFixup || lib.hasInfix sessionTest withTurns.postFixup);
assert hasManagedSessionProof withManagedSession && hasTurnsProof withManagedSession
  && hasEnrollmentProbe withManagedSession && hasEnrollmentMarker withManagedSession && hasAttachProbe withManagedSession
  && hasNewProbe withManagedSession && hasProtectedPageCheck withManagedSession && usesFixedNativeLink withManagedSession
  && !withManagedSession.doCheck && noTestInputs withManagedSession;
assert rejects (managedSession native wrongRevision);
assert rejects (managedSession mismatchedNative native.sourceRevision);
assert rejects (downstreamManagedSession.override { snajpagentPackage = null; });
assert rejects (downstreamManagedSession.override { snajpagentPackage = native // { inherit (pkgs.hello) outPath; }; });
assert rejects (downstreamManagedSession.override { codexWebSrc = pkgs.hello; });
assert rejects (withTurns.override { snajpagentNativeTeamRevision = native.sourceRevision; });
assert rejects (withNativeTeam.override { snajpagentNativeTeamRevision = wrongRevision; });
assert rejects (withNativeTeam.override { snajpagentPackage = mismatchedNative; });
assert !(lib.hasInfix nativeTeamMarker withManagedSession.postFixup ||
  lib.hasInfix nativeTeamMarker withNativeTeam.postInstall);
assert hasNativeTeamProof withNativeTeam && hasManagedSessionProof withNativeTeam &&
  usesFixedNativeLink withNativeTeam && !withNativeTeam.doCheck && noTestInputs withNativeTeam;
assert stagesNativeTeamTestStore "$team_tmp" withNativeTeam.postFixup
  && !(lib.hasInfix ''"$team_tmp/tests/test_store"'' withManagedSession.postFixup);
assert rejects (withManagedSession.override { snajpagentNativeTeamGoalsRevision = native.sourceRevision; });
assert rejects (withNativeTeamGoals.override { snajpagentNativeTeamGoalsRevision = wrongRevision; });
assert rejects (withNativeTeamGoals.override { snajpagentPackage = mismatchedNative; });
assert !(lib.hasInfix nativeTeamGoalsMarker withNativeTeam.postFixup ||
  lib.hasInfix nativeTeamGoalsMarker withNativeTeamGoals.postInstall);
assert hasNativeTeamGoalsProof withNativeTeamGoals && hasManagedSessionProof withNativeTeamGoals &&
  usesFixedNativeLink withNativeTeamGoals && !withNativeTeamGoals.doCheck && noTestInputs withNativeTeamGoals;
assert !(lib.hasInfix nativeDirectMarker withNativeTeamGoals.postFixup);
assert rejects (withNativeDirect.override { snajpagentManagedSessionRevision = null; });
assert rejects (withNativeDirect.override { snajpagentNativeDirectRevision = wrongRevision; });
assert rejects (withNativeDirect.override { snajpagentPackage = mismatchedNative; });
assert if nativeDirectSHA256 != null then
  hasNativeDirectProof withNativeDirect && hasManagedSessionProof withNativeDirect
    && usesFixedNativeLink withNativeDirect && noTestInputs withNativeDirect
    && !(lib.hasInfix nativeTeamMarker withNativeDirect.postFixup
      || lib.hasInfix nativeTeamGoalsMarker withNativeDirect.postFixup
      || lib.hasInfix nativeTeamFallbackMarker withNativeDirect.postFixup)
    && hasNativeTeamGoalsProof withNativeTeamGoalsAndDirect
    && hasNativeDirectProof withNativeTeamGoalsAndDirect
    && lib.hasInfix nativeTeamFallbackMarker withNativeTeamGoalsAndDirect.postFixup
else rejects withNativeDirect;
assert !lib.hasInfix nativeFileContinuityMarker package.postFixup;
assert if fileContinuitySHA256 != null then
  hasNativeFileContinuityProof withManagedSession
else !lib.hasInfix nativeFileContinuityMarker withManagedSession.postFixup;
assert !(lib.hasInfix wholeForkMarker package.postFixup ||
  lib.hasInfix wholeForkDirectV1Marker withManagedSession.postFixup);
assert if wholeForkSHA256 != null then
  hasWholeForkProof withManagedSession && hasWholeForkProof withNativeDirect
    && lib.hasInfix wholeForkDirectV1Marker withNativeDirect.postFixup
    && lib.hasInfix '' '{"schema":1,"native_whole_fork_direct_v1_contract":1}' >"$direct_v1_marker"'' withNativeDirect.postFixup
    && lib.hasInfix ''chmod 0444 "$direct_v1_marker"'' withNativeDirect.postFixup
else !(lib.hasInfix wholeForkMarker withManagedSession.postFixup ||
  (nativeDirectSHA256 != null && lib.hasInfix wholeForkDirectV1Marker withNativeDirect.postFixup));
assert !(lib.hasInfix nativeTeamFallbackMarker withManagedSession.postFixup ||
  lib.hasInfix nativeTeamFallbackMarker withNativeTeam.postInstall);
assert if nativeTeamFallbackSHA256 != null then
  hasNativeTeamFallbackProof withNativeTeam
else !(lib.hasInfix nativeTeamFallbackMarker withNativeTeam.postFixup ||
  lib.hasInfix nativeTeamFallbackProbe withNativeTeam.postFixup);
assert self.apps.${system}.workspace-host.program == "${package}/bin/workspace-host";
assert checkedPackage.doCheck && self.checks.${system}.package.drvPath == checkedPackage.drvPath;
assert package ? rubyChecks && builtins.all (name: builtins.elem name checkNames)
  (builtins.attrNames package.rubyChecks);
assert package.rubyChecks.ruby-verification.drvPath == rubyCheckSet.all.drvPath;
assert package.rubyChecks.ruby-essential-verification.drvPath == rubyCheckSet.essential.drvPath;
assert aggregateCovers rubyCheckSet.all shardNames && aggregateCovers rubyCheckSet.essential essentialShards;
assert builtins.length (lib.unique essentialShards) == 5;
assert builtins.all (name: lib.hasSuffix "-0-of-1" rubyCheckSet.checks.${name}.name) essentialShards;
assert !(hasInput rubyCheckSet.essential rubyCheckSet.all);
assert !(package ? preCheck) && (package.nativeCheckInputs or [ ]) == [ ];
assert noTestInputs package && noTestInputs assets && noTestInputs shell && noTestInputs composed;
assert assets.doCheck == false && checkedAssets.doCheck;
assert hasInput package assets && !(hasInput package checkedAssets);
assert hasInput checkedPackage checkedAssets && !(hasInput checkedPackage rubyCheckSet.all);
assert lib.hasInfix "node --test editor.test.mjs" checkedAssets.checkPhase;
assert builtins.all (command: lib.hasInfix command checkedPackage.checkPhase) [
  "go test -json -timeout=15m ./..." "node --test" "codex_web_pin_test.sh" "codex_protocol_contract.py"
];
assert builtins.all (input: builtins.elem input checkedPackage.nativeBuildInputs)
  [ pkgs.nodejs pkgs.playwright-test pkgs.ruby pkgs.tmux ];
assert composed.doCheck == false && checkedComposed.doCheck;
assert hasInput checkedComposed checkedAssets && !(hasInput checkedComposed rubyCheckSet.all);
assert lib.hasInfix "# downstream installation" checkedComposed.postInstall;
assert builtins.all (input: builtins.elem (toString (lib.getDev input)) (map toString shell.nativeBuildInputs))
  (checkedPackage.nativeBuildInputs ++ [ pkgs.go pkgs.ruby pkgs.git pkgs.nix pkgs.nodejs pkgs.jq ]);
assert shell.GOFLAGS == "-mod=readonly";
assert builtins.length essentialNames == 12 && builtins.length (lib.unique essentialNames) == 12;
assert builtins.all (name: builtins.elem name checkNames)
  (essentialNames ++ compositionNames ++ hostNames ++ shardNames ++ [ "session-creation" "session-archive-lifecycle" ]);
# The native cache gate is a separate, build-disabled step before product checks.
assert builtins.all (section: lib.hasInfix nativePreflight section) [ fast extended archive host creation ];
assert installables fast == cachedNative ++ [ ".#pi-sdk-source" ] ++ targets essentialNames && buildCount fast == 3;
assert lib.hasInfix "run: nix build --no-link --print-build-logs .#pi-sdk-source\n      - name: Evaluate all checks\n        run: nix flake check --no-build --print-build-logs" fast;
assert !(lib.hasInfix "\n    if:" fast) && !(lib.hasInfix "\n    needs:" fast);
assert dispatchOnly extended && dispatchOnly archive && dispatchOnly host;
assert installables extended == cachedNative ++ targets compositionNames && buildCount extended == 2;
assert installables archive == cachedNative ++ targets [ "session-archive-lifecycle" ] && buildCount archive == 2;
assert installables host == cachedNative ++ targets hostNames && buildCount host == 2;
assert installables creation == cachedNative ++ targets [ "session-creation" ] && buildCount creation == 2;
assert !(lib.hasInfix "\n    if:" creation) && !(lib.hasInfix "\n    needs:" creation);
assert !(builtins.elem "session-creation-extended" checkNames)
  && self.packages.${system} ? session-creation-extended;
pkgs.runCommand "dev-workspace-package-check-separation" { } ''
  echo "12 essential targets; full Ruby and extended checks preserved separately"
  touch "$out"
''
