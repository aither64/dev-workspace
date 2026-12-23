# Evaluation of the package interfaces with symbolic outputs. No builds.
{ lib, measured ? { }, workerRoots ? null, liveWorkspace ? null }:
let
  fake = name: revision:
    rec {
      type = "derivation";
      outPath = "/nix/store/00000000000000000000000000000000-${name}";
      drvPath = "${outPath}.drv";
      src = outPath;
      sourceRevision = revision;
      overrideAttrs = _: fake "${name}-decoder" revision;
    };
  rolePackage = role: package:
    package // lib.optionalAttrs (builtins.hasAttr role measured) {
      outPath = lib.removeSuffix "/bin/snajpagent" measured.${role}.executable;
    };
  writer = rolePackage "writer" (fake "recovery-writer" "c241cc855afcca9b3729ee65edcfbd1de4fa2bd7") //
    lib.optionalAttrs (measured ? decoder) {
      overrideAttrs = _: fake "recovery-writer-decoder" writer.sourceRevision // {
        outPath = measured.decoder.executable;
      };
    };
  own = rolePackage "awareOwnReader" (fake "recovery-own-reader" "a17947484e2e88c959052ae3b2dc05c2a26ab9da");
  passive = rolePackage "passiveViewerReader" (fake "recovery-passive-reader" "ad9f7708577e7394db2a16f4f55287a0d11aa9de" // {
    outPath = "/nix/store/05rw3a3xz0xmrhbd31bxrdwg062j05j3-snajpagent-0.99.9-ad9f7708";
  });
  liveH = fake "live-h" null // {
    outPath = "/nix/store/apissamx13yn1waqccfdsrwga104wap2-dev-workspace-0.2.0";
  };
  fixtureH = fake "fixture-h" null // {
    outPath = "/nix/store/w162mib3pki9ipmm7hq1sfdi1n08r74s-dev-workspace-0.2.0";
  };
  liveD = fake "live-d" null // {
    outPath = "/nix/store/sqjaycdfiwr8wkwcmh3wabs4kjqw21j6-dev-workspace-0.2.0";
  };
  fixtureD = fake "fixture-d" null // {
    outPath = "/nix/store/a2wp45sy951xp6rkv8dllj5gymzvyiax-dev-workspace-0.2.0";
  };
  store = outPath: fake "retained" null // { inherit outPath; };
  livePriorB = store "/nix/store/ygwcrfhqzgd3n5a5ixd75a54ig615j38-dev-workspace-0.2.0";
  fixturePriorB = store "/nix/store/nwxp0120n0898b4s9ry9vzm994qnpz2k-dev-workspace-0.2.0";
  liveCompanion = store "/nix/store/f8x84g40k7r6rrzl579wyxdmzdn5jl5w-dev-workspace-a-service-writer";
  fixtureCompanion = store "/nix/store/p7hmn65wlfgzjhlyd22ixsi2qcimwm29-dev-workspace-a-service-writer";
  digest = c: lib.concatStrings (lib.replicate 64 c);
  proof = {
    inherit writer;
    writerSHA256 = measured.writer.sha256 or (digest "a");
    decoderSHA256 = measured.decoder.sha256 or (digest "b");
    ownReader = { package = own; sha256 = measured.awareOwnReader.sha256 or (digest "c"); };
    passiveReader = { package = passive; sha256 = measured.passiveViewerReader.sha256 or (digest "d"); };
  };
  # Existing package recipe, with unrelated package inputs kept symbolic.
  source = builtins.appendContext "/nix/store/00000000000000000000000000000000-fixture-source" {
    "/nix/store/00000000000000000000000000000000-fixture-source".path = true;
  };
  recipe = import ../workspace-portal.nix {
    lockedLinuxNative = _: revision:
      if revision == null then null else assert revision == writer.sourceRevision; writer;
    verifyComposer = _: _: true;
    standaloneAttach = null;
    standaloneEnrollment = null;
    standaloneManagedNew = null;
    standaloneGatewayTurns = null;
    nativeLocales = fake "locales" null;
  };
  package = args: recipe (builtins.intersectAttrs (builtins.functionArgs recipe) ({
    inherit lib;
    src = source;
    bash = fake "bash" null;
    buildNpmPackage = _: fake "review-assets" null;
    coreutils = fake "coreutils" null;
    git = fake "git" null;
    gh = fake "gh" null;
    jq = if workerRoots == null then fake "jq" null else workerRoots.jq;
    makeWrapper = fake "wrapper" null;
    nodejs = fake "node" null;
    nix = fake "nix" null;
    openssl = fake "openssl" null;
    openssh = fake "openssh" null;
    python3 = fake "python" null // { withPackages = _: fake "contract-python" null; };
    ruby = fake "ruby" null;
    runCommand = _: _: _: fake "command" null;
    systemd = fake "systemd" null;
    tmux = fake "tmux" null;
    util-linux = fake "util-linux" null;
    buildGoModule = attrs: attrs;
    codex = fake "codex" null;
    codexModelCatalog = "/fixture/models.json";
    codexWebSrc = source;
    codexWebVersion = "fixture";
    piWorker = fake "pi-worker" null;
    piRuntimeManifest = "/fixture/pi.json";
    playwright-test = fake "playwright-test" null;
    routerSocket = "/run/fixture.sock";
    writeText = name: value:
      if name == "dev-workspace-snajpagent-recovery-pair.json" then "recovery-pair-content:${value}" else value;
  } // args));
  owner = extra: package ({
    snajpagentPackage = writer;
    snajpagentManagedSessionRevision = writer.sourceRevision;
    snajpagentNativeTeamRevision = writer.sourceRevision;
    snajpagentRoomRecovery = proof;
  } // extra);
  basePair = {
    workspaceName = "fixture";
    workspaceRoot = "/home/developer/workspace";
    runtimePackage = fake "runtime-a" null;
    pairedPackage = fake "paired-b" null;
    primaryPackage = fake "fresh-r" null;
    historyReader = {
      package = fake "retained-reader" "0cca80ce3670c2f8e26af0cedc19803fb18e8b6e";
      revision = "0cca80ce3670c2f8e26af0cedc19803fb18e8b6e";
    };
    freshManagedNew = true;
  };
  ownProof = (owner { }).passthru.roomRecovery;
  recovery = fake "recovery-app" null // { roomRecovery = ownProof; };
  viewer = extra: package { portalServing = basePair // extra; };
  regular = viewer { };
  paired = viewer { recoveryPackage = recovery; };
  rejected = value: !(builtins.tryEval (builtins.deepSeq value true)).success;
  marker = ''{"schema":1,"room_recovery_contract":1}'';
  declaration = ''"recoveryPackage":"${recovery}"'';
  pairOwner = sourcePackage: owner {
    snajpagentRoomRecovery = proof // { inherit sourcePackage; };
  };
  pairMarker = "snajpagent-recovery-pair.json";
  ordinaryUpdateMarker = "snajpagent-update.json";
  emitted = candidate:
    let tail = lib.splitString "'recovery-pair-content:" (builtins.unsafeDiscardStringContext candidate.postFixup);
    in assert builtins.length tail == 2;
      builtins.head (lib.splitString "'" (lib.last tail));
  liveMarker = emitted (pairOwner liveH);
  priorB = fake "recovery-prior-b" null // lib.optionalAttrs (workerRoots != null) { outPath = workerRoots.priorB; };
  companion = fake "recovery-companion" null // lib.optionalAttrs (workerRoots != null) { outPath = workerRoots.companion; };
  rootOptions = {
    snajpagentRecoveryPriorB = priorB;
    snajpagentRecoveryCompanion = companion;
  };
  workerOwner = owner rootOptions;
  workerLinks = "libexec/workspace-portal/recovery-";
  orderedOwner = prior: guard: sourcePackages: owner {
    snajpagentRecoveryPriorB = prior;
    snajpagentRecoveryCompanion = guard;
    snajpagentRoomRecovery = proof // { inherit sourcePackages; };
  };
  liveOwner = orderedOwner livePriorB liveCompanion;
  fixtureOwner = orderedOwner fixturePriorB fixtureCompanion;
  dualApp = liveOwner [ liveH liveD ];
  fixtureApp = fixtureOwner [ fixtureH fixtureD ];
  dualMarker = emitted dualApp;
  fixtureMarker = emitted fixtureApp;
  fixtureViewerScope = basePair // {
    pairedPackage = fixturePriorB;
    runtimePackage = store "/nix/store/k4cyrpi5mq3miki7izpiic9mqlv1sjli-dev-workspace-0.2.0";
  };
  liveViewerScope = basePair // {
    pairedPackage = livePriorB;
    runtimePackage = store "/nix/store/n8j73jgpzpv239kjmblp2bnis9j92xjl-dev-workspace-0.2.0";
  } // lib.optionalAttrs (liveWorkspace != null) {
    inherit (liveWorkspace) workspaceName workspaceRoot;
  };
  updateHost = fake "linked-update-host" null;
  orderedViewer = scope: app: package {
    portalServing = scope // {
      inherit updateHost;
      recoveryPackage = recovery // { roomRecovery = app.passthru.roomRecovery; };
    };
  };
  fixtureViewer = orderedViewer fixtureViewerScope fixtureApp;
  liveViewer = orderedViewer liveViewerScope dualApp;

  markerFor = sources: {
    schema = 2;
    sources = map toString sources;
    reader = "${passive}/bin/snajpagent";
  };
in
assert map toString [ ownProof.writer ownProof.ownReader.package ownProof.passiveReader.package ] ==
  map toString [ writer own passive ];
assert lib.hasInfix marker (owner { }).postFixup;
assert !(lib.hasInfix marker (owner { snajpagentRoomRecovery = null; }).postFixup);
assert lib.hasInfix (toString (writer.overrideAttrs { })) (owner { }).postFixup;
assert lib.hasInfix proof.decoderSHA256 (owner { }).postFixup;
assert lib.hasInfix "snajpagent-recovery-decoder" (owner { }).postFixup;
assert lib.hasInfix "snajpagent-recovery-reader" (owner { }).postFixup;
assert !(lib.hasInfix marker regular.postFixup) && !(lib.hasInfix marker paired.postFixup);
assert !(regular.passthru ? roomRecovery) && !(paired.passthru ? roomRecovery);
assert !(lib.hasInfix declaration (builtins.unsafeDiscardStringContext regular.postFixup)) && lib.hasInfix declaration (builtins.unsafeDiscardStringContext paired.postFixup);
assert (lib.filter (flag: !(lib.hasPrefix "-X main.portalServingRecovery" flag)) paired.ldflags) == regular.ldflags;
assert builtins.elem "-X main.portalServingRecoveryIntervalReader=${passive}/bin/snajpagent" paired.ldflags;
assert builtins.elem "-X main.portalServingRecoveryPackage=${recovery}" paired.ldflags;
assert rejected (owner { snajpagentRoomRecovery = proof // { writer = fake "other" writer.sourceRevision; }; }).passthru.roomRecovery;
assert rejected (owner { snajpagentRoomRecovery = proof // { decoderSHA256 = ""; }; }).passthru.roomRecovery;
assert rejected (owner { snajpagentRoomRecovery = proof // {
  writer = writer // { sourceRevision = "8a18d359e81d75c458b188860a3f6c14d20e1874"; };
}; }).passthru.roomRecovery;
assert rejected (owner { snajpagentRoomRecovery = proof // {
  ownReader = proof.passiveReader;
  passiveReader = proof.ownReader;
}; }).passthru.roomRecovery;
assert rejected (owner { snajpagentRoomRecovery = proof // { passiveReader = proof.passiveReader // {
  package = passive // { inherit (own) outPath; };
}; }; }).passthru.roomRecovery;
assert rejected (owner { portalServing = basePair; }).passthru.roomRecovery;
assert rejected (viewer { recoveryPackage = fake "unqualified-app" null; }).postFixup;
assert rejected (viewer { recoveryPackage = recovery // { inherit (basePair.primaryPackage) outPath; }; }).postFixup;
assert !(lib.hasInfix pairMarker (owner { }).postFixup);
assert !(lib.hasInfix pairMarker regular.postFixup) && !(lib.hasInfix pairMarker paired.postFixup);
assert !(lib.hasInfix ordinaryUpdateMarker (pairOwner liveH).postFixup);
assert !(lib.hasInfix ''"$out/share/dev-workspace/snajpagent-native-direct.json"'' (pairOwner liveH).postFixup);
assert builtins.fromJSON liveMarker == markerFor [ liveH ];
assert lib.hasInfix "install -Dm444 'recovery-pair-content:" (pairOwner liveH).postFixup;
assert lib.hasInfix ''cmp - "$source_markers/snajpagent-native-direct.json"'' (pairOwner liveH).postFixup;
assert lib.hasInfix pairMarker (pairOwner liveH).postFixup;
assert rejected (pairOwner basePair.primaryPackage).passthru.roomRecovery;
assert rejected (pairOwner [ liveH fixtureH ]).passthru.roomRecovery;
assert rejected (pairOwner (toString liveH)).passthru.roomRecovery;
assert rejected (pairOwner fixtureH).passthru.roomRecovery;
assert rejected (owner { snajpagentNativeDirectRevision = writer.sourceRevision; }).postFixup;
assert lib.hasInfix "${workerLinks}prior-b" workerOwner.postFixup;
assert lib.hasInfix "${workerLinks}companion" workerOwner.postFixup;
assert !(lib.hasInfix "${workerLinks}prior-b" (owner { }).postFixup);
assert !(lib.hasInfix "${workerLinks}companion" paired.postFixup);
assert !(lib.hasInfix "run-selected-portal" workerOwner.postFixup);
assert rejected (owner { snajpagentRecoveryPriorB = priorB; }).postFixup;
assert rejected (owner { snajpagentRecoveryCompanion = companion; }).postFixup;
assert rejected (owner (rootOptions // { snajpagentRecoveryCompanion = priorB; })).postFixup;
assert rejected (package rootOptions).postFixup;
assert rejected (owner (rootOptions // { portalServing = basePair; })).postFixup;
assert builtins.fromJSON dualMarker == markerFor [ liveH liveD ];
assert lib.hasInfix "${liveH}/bin/snajpagent" dualApp.postFixup;
assert lib.hasInfix "${liveD}/bin/snajpagent" dualApp.postFixup;
assert !(lib.hasInfix ordinaryUpdateMarker dualApp.postFixup);
assert builtins.fromJSON fixtureMarker == markerFor [ fixtureH fixtureD ];
assert lib.hasInfix "${fixtureH}/bin/snajpagent" fixtureApp.postFixup;
assert lib.hasInfix "${fixtureD}/bin/snajpagent" fixtureApp.postFixup;
assert !(lib.hasInfix ordinaryUpdateMarker fixtureApp.postFixup);
assert lib.hasInfix declaration fixtureViewer.postFixup && lib.hasInfix (toString updateHost) fixtureViewer.postFixup;
assert liveWorkspace == null || (lib.hasInfix declaration liveViewer.postFixup && lib.hasInfix (toString updateHost) liveViewer.postFixup);
assert rejected (liveOwner [ liveD liveH ]).postFixup;
assert rejected (liveOwner [ liveH ]).postFixup;
assert rejected (liveOwner [ liveD ]).postFixup;
assert rejected (liveOwner [ ]).postFixup;
assert rejected (liveOwner [ liveH liveH ]).postFixup;
assert rejected (liveOwner [ fixtureH liveD ]).postFixup;
assert rejected (liveOwner [ liveH basePair.primaryPackage ]).postFixup;
assert rejected (liveOwner [ fixtureH fixtureD ]).postFixup;
assert rejected (fixtureOwner [ liveH liveD ]).postFixup;
assert rejected (fixtureOwner [ fixtureH liveD ]).postFixup;
assert rejected (fixtureOwner [ liveH fixtureD ]).postFixup;
assert rejected (fixtureOwner [ fixtureD fixtureH ]).postFixup;
assert rejected (fixtureOwner [ fixtureH ]).postFixup;
assert rejected (fixtureOwner [ fixtureH fixtureH ]).postFixup;
assert rejected (orderedOwner fixturePriorB liveCompanion [ fixtureH fixtureD ]).postFixup;
assert rejected (orderedOwner livePriorB fixtureCompanion [ liveH liveD ]).postFixup;
assert rejected (orderedViewer fixtureViewerScope dualApp).postFixup;
assert liveWorkspace == null || rejected (orderedViewer liveViewerScope fixtureApp).postFixup;
assert rejected (orderedViewer (fixtureViewerScope // { inherit (liveViewerScope) pairedPackage; }) fixtureApp).postFixup;
assert rejected (orderedViewer (fixtureViewerScope // { inherit (liveViewerScope) runtimePackage; }) fixtureApp).postFixup;
assert rejected (orderedViewer (fixtureViewerScope // { workspaceName = "other-workspace"; }) fixtureApp).postFixup;
assert rejected (orderedViewer (fixtureViewerScope // { workspaceRoot = "/wrong-workspace"; }) fixtureApp).postFixup;
assert rejected (orderedViewer (builtins.removeAttrs fixtureViewerScope [ "workspaceName" ]) fixtureApp).postFixup;
assert rejected (orderedViewer (builtins.removeAttrs fixtureViewerScope [ "workspaceRoot" ]) fixtureApp).postFixup;
assert liveWorkspace == null || rejected (orderedViewer (liveViewerScope // { inherit (fixtureViewerScope) workspaceName; }) dualApp).postFixup;
assert liveWorkspace == null || rejected (orderedViewer (liveViewerScope // { inherit (fixtureViewerScope) workspaceRoot; }) dualApp).postFixup;
assert liveWorkspace == null || rejected (orderedViewer (builtins.removeAttrs liveViewerScope [ "workspaceName" ]) dualApp).postFixup;
assert liveWorkspace == null || rejected (orderedViewer (builtins.removeAttrs liveViewerScope [ "workspaceRoot" ]) dualApp).postFixup;
assert rejected (orderedViewer fixtureViewerScope (fixtureOwner [ fixtureD fixtureH ])).postFixup;
assert rejected (owner (rootOptions // {
  snajpagentRoomRecovery = proof // { sourcePackage = liveH; sourcePackages = [ liveH liveD ]; };
})).postFixup;
assert rejected (owner { snajpagentRoomRecovery = proof // { sourcePackages = [ liveH liveD ]; }; }).postFixup;
{
  owner = "qualified marker and exact tuple";
  viewer = "passive interval reader, no owner marker";
  legacy = "no recovery reader or marker";
  dualSourceViewers = if liveWorkspace == null then [ "fixture" ] else [ "fixture" "live" ];
  negative = if liveWorkspace == null then 44 else 49;
  ownerFixup = lib.optionalString (workerRoots != null) workerOwner.postFixup;
  schema2 = liveMarker;
  schema2HD = dualMarker;
  schema2StockHD = fixtureMarker;
}
