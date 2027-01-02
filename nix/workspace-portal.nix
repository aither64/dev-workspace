{
  lockedLinuxNative,
  verifyComposer,
  standaloneAttach,
  standaloneEnrollment,
  standaloneManagedNew,
  standaloneGatewayTurns,
  nativeLocales,
}:
{
  activationEnvironmentAliases ? [ ],
  bash,
  buildGoModule,
  buildNpmPackage,
  coreutils,
  doCheck ? false,
  codex,
  codexModelCatalog,
  codexWebSrc,
  codexWebVersion,
  git,
  gh,
  jq,
  lib,
  makeWrapper,
  nodejs,
  nix,
  openssl,
  openssh,
  piWorker,
  piRuntimeManifest,
  playwright-test,
  python3,
  ruby,
  runCommand,
  routerSocket,
  snajpagentPackage ? null,
  snajpagentManagedSessionRevision ? null,
  snajpagentNativeTeamRevision ? null,
  snajpagentNativeTeamGoalsRevision ? null,
  snajpagentNativeDirectRevision ? null,
  snajpagentRoomRecovery ? null,
  snajpagentRecoveryPriorB ? null,
  snajpagentRecoveryCompanion ? null,
  systemd,
  teamConfig ? null,
  coordinationConfig ? null,
  machineIdentityConfig ? null,
  integrationConfig ? null,
  piProviderConfig ? null,
  piDirectProviderConfig ? null,
  piModelConfig ? null,
  providerFallbackConfig ? null,
  portalServing ? null,
  tmux,
  userNamespace ? "dev-workspaces",
  util-linux,
  writeText,
  extensions ? { },
  src,
}:
let
  aServiceWriter = if portalServing == null then null else portalServing.aServiceWriter or null;
  previousPrimary = if portalServing == null then null else portalServing.previousPrimaryPackage or null;
  retainedUpdateLink = if updatePackage == null then null else updatePackage.retainedUpdateLink or null;
  retainedUpdateCLI = if updatePackage == null then null else updatePackage.retainedUpdateCLI or null;
  updatePackage = if portalServing == null then null else portalServing.updatePackage or null;
  updateRoomVerifier = if portalServing == null then null else portalServing.updateRoomVerifier or null;
  recoveryPackage = if portalServing == null then null else portalServing.recoveryPackage or null;
  recoverySelection = if recoveryPackage == null then null else recoveryPackage.roomRecovery or null;
  servingReader = if portalServing == null then null else portalServing.historyReader or null;
  earlierHistoryReaderRevision = "f4ccd57b02be9dc3ad5b6922cca285ad2f103557";
  earlierFrontierReaderRevision = "772dc353cb2302694d826c2cd382071cebc0e3d0";
  retainedReaderProofs = {
    "6e5946ded608756dd15f6cd114fc1e569aeeca00" = "c070fab4a9904b983710f2832f376f86fdc83619d77f8ed355aae2b6c14a517b";
    "${earlierHistoryReaderRevision}" = "af621540625233207250a604f2f0ae661ba6b45bd9048ab1e0757737e76aec07";
    "${earlierFrontierReaderRevision}" = "fd5f828df0c90d60c615047b18ad479464548a1ad2cb0c00317f450104072e5a";
  };
  retainedReaderSHA256 = if servingReader == null then null else retainedReaderProofs.${servingReader.revision} or null;
  qualifiedRetainedReader = retainedReaderSHA256 != null;
  primaryPackage = if portalServing == null then null else portalServing.primaryPackage or null;
  # Detached CLIs already in running sessions require the same primary and
  # latest update link they observed at launch. Their supervisor stays put.
  legacyPrimary = if updatePackage == null then null else updatePackage.previousPrimary or null;
  primaryServingReader = if portalServing == null then null else portalServing.primaryHistoryReader or null;
  savedNServingReader = if portalServing == null then null else portalServing.savedNHistoryReader or null;
  savedRServingReader = if portalServing == null then null else portalServing.savedRHistoryReader or null;
  newPrimaryWriterRevision = "a3b672cd62b73af1f699eda0de2512473da174ed";
  rebasedPrimaryWriterRevision = "37f4aa8e64a0edfd12699b4f91c4ceda49e6be26";
  ordinaryPrimaryWriterRevision = "2b541f31408ffcd06172319db70eaf649a8edaf1";
  savedRPackages = [
    "/nix/store/frpbnrv6dp1yajpfgldfv6ji87fk89nb-dev-workspace-0.2.0"
    "/nix/store/0ag36gzhnj2qnakk66cbyxf6qsg6fwrf-dev-workspace-0.2.0"
  ];
  originalPrimaryReaderProof = {
    revision = "0cca80ce3670c2f8e26af0cedc19803fb18e8b6e";
    sha256 = "6924e59d074d2ebed099d1cebefb1ec69c923c5ecb2bcf39af362ac1e3dd0b3b";
  };
  viewerPrimaryReaderProof = {
    revision = "4dff61b1f024810e52199f642c9423afde116e45";
    sha256 = "39e9e319bacf2910fd96827c8c5c0a1bfc4d58c07117c78b292fde35e97118e5";
  };
  rebasedOwnReaderProof = {
    revision = "7a03f41c7fb1129846c28603ab0490b9dbc352e7";
    sha256 = "21e27c65f9ced950590723f3395651e819b78570da2c9293104ee6d5ffefefca";
  };
  rebasedViewerReaderProof = {
    revision = "6b462bdd4cefe0b86967c838567cc26349e9d824";
    sha256 = "9f01499471dc03f5ba3736a6743a4e7462995c9ec8bb959e77d53a3433e6e012";
  };
  ordinaryOwnReaderProof = {
    revision = "a17947484e2e88c959052ae3b2dc05c2a26ab9da";
    sha256 = "be1e7bea2fccc4146f162afe9fa5281bec6fead3f625df889eea7e19bad2b8b2";
  };
  # Keep the original reader available for existing recovery pairs.
  selectionReader = "/nix/store/0h8ssdalifswlvazhrmysqd480w2lx5j-snajpagent-0.99.9-ad9f7708";
  peerReader = "/nix/store/4g2bylmn6rq6s8gh3lhcd5fpswniz4p5-snajpagent-0.99.9-ad9f7708";
  activeReader = "/nix/store/k3dhwaw62ncp2n48l1a37z0s6yk0am09-snajpagent-0.99.9-ad9f7708";
  prefixReader = "/nix/store/njg6crdcc0l1vvn7v0h094bb5jp486hz-snajpagent-0.99.9-ad9f7708";
  deferredReader = "/nix/store/w0gjagmc67zhjdcghs29p4g3374b5sms-snajpagent-0.99.9-ad9f7708";
  pagingReader = "/nix/store/mf8kdan7da9kfcv5m2hgn9l26fl1d3in-snajpagent-0.99.9-ad9f7708";
  accountingReader = "/nix/store/m4wm32w4pn7yzwi1nry6dciycnhr58q7-snajpagent-0.99.9-ad9f7708";
  pipelineReader = "/nix/store/j4rihcpjfy30a1x4xni4i66d254383jg-snajpagent-0.99.9-ad9f7708";
  peerTimerReader = "/nix/store/1l42qyiq9b7yavmgn4gl4hp75lqb8jr4-snajpagent-0.99.9-ad9f7708";
  frontierReader = "/nix/store/5dzanfrrzm1ahdvfgg9kg4cs92xpna15-snajpagent-0.99.9-ad9f7708";
  joinedRoomReader = "/nix/store/l2gv16wcgwr11h5rdzj9rw3q13bxp75x-snajpagent-0.99.9-ad9f7708";
  providerReaders = {
    "${frontierReader}" =
      "d9d66c5bd946f4cc1a96857a3f00cb5bd81371a92f6eebbec2d968946d53eff6";
    "${joinedRoomReader}" =
      "7413ac62ae7564da93b92f176bd1f5c3e9a429f9af065c515425e69b9ace59ae";
    "${peerTimerReader}" =
      "981654b264fe3fe179e61047568895e768c4861f9f043f43965a51d24a0eb7a9";
    "${pipelineReader}" =
      "1b97157ab2c32941d4ec5fccaa8c3c998c0df08b59a68225bbcbf1bed152cebe";
    "${accountingReader}" =
      "48500f3718eaf7c08064648dc9adc67359d190d4d3100972414442befbf6dd4e";
    "${pagingReader}" =
      "f00e8e1ee329d3b4dd78f188030d3038cfc401b384020b8195de13a28bfce734";
    "${deferredReader}" =
      "b580c5f1f2bad9a19ed732cfd18bbbc7618546c0e48569663c51d65f628380db";
    "${prefixReader}" =
      "295c65c80b2ea19c2d87e7403da6fad0b346dc76523d47517fad0c074511f102";
    "${activeReader}" =
      "249a925895b7bc1ab30e607d5485e6630325fcfeaaa830918a2a8b8a0f924b6e";
    "${peerReader}" =
      "d66559a713c11539de07d193fd5ff7d6cd573d32c82b82448ab83f57266f02a7";
    "/nix/store/5a10dim5wy16v0a6zm53i6inp3wbagni-snajpagent-0.99.9-ad9f7708" =
      "d203a618d7618cadfe424755cda3e35db9356664bfd66ff3aa3475cdf1395619";
    "/nix/store/gfqim1ham2l8ivqgcmhp38whmgqyr5f5-snajpagent-0.99.9-ad9f7708" =
      "80dee49f4a34ca8702e7cc7f62a5c921b0dba30777bd0d21074c5f52d9d6515c";
  };
  providerDigest = if ordinaryPrimaryViewer && ordinaryPredecessors != [ ] && primaryServingReader != null
    then providerReaders.${builtins.unsafeDiscardStringContext (toString primaryServingReader.package)} or null
    else null;
  readsProviders = providerDigest != null;
  readsSelections = ordinaryPrimaryViewer && ordinaryPredecessors != [ ]
    && primaryServingReader != null && toString primaryServingReader.package == selectionReader;
  ordinaryViewerReaderProof = {
    revision = "ad9f7708577e7394db2a16f4f55287a0d11aa9de";
    sha256 = if readsProviders then providerDigest
      else if readsSelections then "1c1cb9d137f2647e05a16064b1513f99e84e2b368ceb9d684d0c95fa48812162"
      else "9d930e4338d0cf152536a18f9b418ccf19ab58ed9ddbe88afcc06b013e289f1d";
  };
  newPrimaryOwnWriter = (portalServing.useOwnWriter or false)
    && managedSessionPackage != null
    && managedSessionPackage.sourceRevision == newPrimaryWriterRevision;
  rebasedPrimaryOwnWriter = (portalServing.useOwnWriter or false)
    && managedSessionPackage != null
    && managedSessionPackage.sourceRevision == rebasedPrimaryWriterRevision;
  ordinaryPrimaryOwnWriter = (portalServing.useOwnWriter or false)
    && managedSessionPackage != null
    && (managedSessionPackage.sourceRevision == ordinaryPrimaryWriterRevision
        || (nativeProofs.${managedSessionPackage.sourceRevision} or { }) ? ordinaryReaders);
  rebasedPrimaryViewer = savedNServingReader != null;
  ordinaryPrimaryViewer = savedRServingReader != null;
  combinedRecoveryViewer = ordinaryPrimaryViewer && recoveryPackage != null;
  ordinaryPredecessors =
    if ordinaryPrimaryViewer then primaryPackage.ordinaryNewPredecessors or [ ]
    else portalServing.ordinaryPredecessors or [ ];
  ordinarySelectionRevision =
    if ordinaryPrimaryOwnWriter then managedSessionPackage.sourceRevision
    else primaryPackage.ordinaryNewWriterRevision or ordinaryPrimaryWriterRevision;
  savedRPackage =
    if ordinaryPrimaryOwnWriter then
      if ordinaryPredecessors == [ ] then previousPrimary
      else (lib.last ordinaryPredecessors).package.ordinaryNewSavedR or null
    else if ordinaryPrimaryViewer then primaryPackage.ordinaryNewSavedR or null
    else null;
  # Qualify each saved build separately when it shares an upstream revision.
  ordinaryProof = package: revision:
    let proof = nativeProofs.${revision} or { };
    in if package != null && (proof.teamProvider or false) &&
      toString package == "/nix/store/lrsi85bfz9ry2669cpfw73l18rz0g73h-dev-workspace-0.2.0"
    then proof // {
      sha256 = "7a6c29be7b697becbc4412479033d33997b41c434b6849d71216cdc80f309a7e";
      testStoreSHA256 = "1045089d83a4adf434537c293dcb070d5cb1304e373e96fefec51ffd0b567e38";
      teamProvider = false;
      peerSelection = false;
    } else if package != null && (proof.peerSelection or false) &&
      toString package == "/nix/store/amk4hlgd0jwwxaymy8d7dma79akdfx4y-dev-workspace-0.2.0"
    then proof // {
      sha256 = "ebbdf0ef1a801c06e87adb561c2ffa05babb9a3991b21342d726dbfcc78f86b2";
      testStoreSHA256 = "4223eeed98f5bd4de08792628c6b8fff7cf6e07b1d43118de2479e136b059e42";
      peerSelection = false;
    } else if package != null && (proof.peerSelection or false) &&
      toString package == "/nix/store/yg9k2r4qhrx0d3vmyclwkyv07k8w27jg-dev-workspace-0.2.0"
    then proof // {
      sha256 = "424427bdd6c08b36a8a5c0687c0ae6ecf0f7ae48b327bcf34c138e454cdf5935";
      testStoreSHA256 = "9428268f883702c0c3356c5371026c65c200a4ef7245010e99bf980cfa9db4d0";
    } else if package != null && builtins.elem (toString package) [
      "/nix/store/ac6dwbw1yi3sy9f72iqrnmbipmjjggia-dev-workspace-0.2.0"
      "/nix/store/p663rysj7s7b08fvkn3a3q6km4f5hxnm-dev-workspace-0.2.0"
    ] then proof // {
      sha256 = "62eb97d31c57a14cfeddd0bfe0873673fc801ca8a0b697bc2c7790a6338a4fdc";
      testStoreSHA256 = "8c57616b59613a7d78f7a7b5e8dcb2b946a48356a0e7be766f8b7cfa59d79366";
    } else if package != null && builtins.elem (toString package) [
      "/nix/store/x8978284fdln5j3kqhbghqf9sk7arfdv-dev-workspace-0.2.0"
      "/nix/store/wy7ps27rpnimcnfir8lc5jk9indsyjnq-dev-workspace-0.2.0"
      "/nix/store/87bqk5932yicjr4bzgvr0f5ss7ldil86-dev-workspace-0.2.0"
    ] then proof // {
      sha256 = "b84ea6692bce82516340f8cd7563187a5254e1d9119c0de8a52a70799555df73";
      testStoreSHA256 = "bd4af2d74cc45d763d8fe52db3bdf0bff2f00e514c26025fd7a278c73518ee8d";
    } else if package != null && toString package == "/nix/store/jv39kagl99x28k72yykbw4zwwal0mj0q-dev-workspace-0.2.0" then proof // {
      sha256 = "0c608b471f3a6d545521f28dac036a71a9ea7b782bcddaf1c16837b9fcdf300d";
      testStoreSHA256 = "9e1cccf4fa6d44b55a9b703a21e6879491aaaf19298fd91d26020503334704bd";
    } else proof;
  ordinaryWriterProof = ordinaryProof primaryPackage ordinarySelectionRevision;
  validOrdinaryPredecessor = pin:
    builtins.isAttrs pin && builtins.attrNames pin == [ "package" "writerRevision" ]
    && lib.isDerivation pin.package
    && pin.writerRevision == (pin.package.ordinaryNewWriterRevision or ordinaryPrimaryWriterRevision)
    && (pin.writerRevision == ordinaryPrimaryWriterRevision || (nativeProofs.${pin.writerRevision} or { }) ? ordinaryReaders)
    && validSHA256 (nativeProofs.${pin.writerRevision}.sha256 or null);
  ordinaryPredecessorPins = if ordinaryPredecessors == [ ] then null else
    writeText "portal-serving-ordinary-predecessors.json" (builtins.toJSON (map (pin: {
      app = toString pin.package;
      writerSHA256 = (ordinaryProof pin.package pin.writerRevision).sha256;
      boundFailedDirect = nativeProofs.${pin.writerRevision}.boundFailedDirect or false;
    }) ordinaryPredecessors));
  ordinaryWriterQualified =
    validSHA256 (ordinaryWriterProof.sha256 or null)
    && validSHA256 (ordinaryWriterProof.testStoreSHA256 or null)
    && builtins.all (feature: ordinaryWriterProof.${feature} or false) [
      "directSubscription" "fileContinuity" "fixedPrimarySelection" "teamFallback" "wholeFork" "wholeForkDirectV1"
      "roomRecovery"
    ];
  primaryReaderProof =
    if ordinaryPrimaryViewer then ordinaryViewerReaderProof
    else if rebasedPrimaryViewer then rebasedViewerReaderProof
    else viewerPrimaryReaderProof;
  primaryWriterProof =
    if ordinaryPrimaryViewer then ordinaryWriterProof
    else nativeProofs.${if rebasedPrimaryViewer then rebasedPrimaryWriterRevision else newPrimaryWriterRevision};
  validViewerReader = proof: reader:
    builtins.attrNames (builtins.removeAttrs reader [ "readSteps" "sessionTiming" ]) == [ "package" "revision" ]
    && builtins.isBool (reader.readSteps or false)
    && builtins.isBool (reader.sessionTiming or false)
    && lib.isDerivation reader.package
    && reader.revision == proof.revision
    && (reader.package.sourceRevision or null) == reader.revision;
  # A serving artifact cannot become the workspace runtime. Its instance unit
  # and launcher bind the reviewed frontend to one existing runtime closure.
  servingDeclaration =
    if portalServing == null then null else
    let
      reader = servingReader;
      paired = portalServing.pairedPackage or null;
      primary = primaryPackage;
      ownWriter = portalServing ? useOwnWriter;
    in
    assert lib.assertMsg (
      builtins.isAttrs portalServing
      && builtins.all (name: builtins.elem name [ "workspaceName" "workspaceRoot" "runtimePackage" "historyReader" "primaryHistoryReader" "savedNHistoryReader" "savedRHistoryReader" "freshManagedNew" "pairedPackage" "useOwnWriter" "primaryPackage" "previousPrimaryPackage" "ordinaryPredecessors" "recoveryPackage" "updatePackage" "updateHost" "updateRoomVerifier" "aServiceWriter" "startingModels" ]) (builtins.attrNames portalServing)
      && (!(portalServing ? startingModels) || (
        (ordinaryPrimaryOwnWriter || ordinaryPrimaryViewer)
        && builtins.match "roles1_[A-Za-z0-9.-]+_[A-Za-z0-9.-]+_[A-Za-z0-9.-]+_[A-Za-z0-9.-]+" portalServing.startingModels != null
      ))
      && builtins.isBool (portalServing.freshManagedNew or false)
      && builtins.match "[a-z0-9][a-z0-9-]{0,62}" (portalServing.workspaceName or "") != null
      && builtins.match "/[^\n\r]+" (portalServing.workspaceRoot or "") != null
      && lib.isDerivation portalServing.runtimePackage
      && (paired == null || (
        (portalServing.freshManagedNew or false)
        && lib.isDerivation paired
        && toString paired != toString portalServing.runtimePackage
      ))
      && (!ownWriter || (portalServing.useOwnWriter == true && paired != null && reader != null))
      && (aServiceWriter == null || (ownWriter && lib.isDerivation aServiceWriter))
      && (primary == null || (
        !ownWriter
        && paired != null
        && reader != null
        && lib.isDerivation primary
        && toString primary != toString paired
        && toString primary != toString portalServing.runtimePackage
      ))
      && (recoveryPackage == null || (
        primary != null && lib.isDerivation recoveryPackage
        && recoverySelection != null && validRoomRecovery recoveryViewerLane recoverySelection
        && toString recoveryPackage != toString primary
        && toString recoveryPackage != toString paired
        && toString recoveryPackage != toString portalServing.runtimePackage
      ))
      && (!(portalServing ? updatePackage) || (
        ordinaryPrimaryViewer && recoveryPackage == null && lib.isDerivation updatePackage
        && portalServing ? updateHost
        && toString updatePackage != toString primary
        && toString updatePackage != toString paired
        && toString updatePackage != toString portalServing.runtimePackage
        && toString updatePackage != toString savedRPackage
        && !builtins.elem (toString updatePackage) (map (pin: toString pin.package) ordinaryPredecessors)
      ))
      && (!(portalServing ? updateHost) || (
        (recoveryPackage != null || updatePackage != null) && lib.isDerivation portalServing.updateHost
      ))
      && (!(portalServing ? updateRoomVerifier) || (
        updatePackage != null && builtins.isAttrs updateRoomVerifier
        && builtins.attrNames updateRoomVerifier == [ "package" "sha256" ]
        && lib.isDerivation updateRoomVerifier.package
        && (!(updatePackage ? roomVerifier) ||
          toString updateRoomVerifier.package == toString updatePackage.roomVerifier)
        && builtins.isString updateRoomVerifier.sha256
        && builtins.match "[0-9a-f]{64}" updateRoomVerifier.sha256 != null
      ))
      && (previousPrimary == null || (
        ownWriter
        && primary == null
        && lib.isDerivation previousPrimary
        && toString previousPrimary != toString paired
        && toString previousPrimary != toString portalServing.runtimePackage
      ))
      && (!qualifiedRetainedReader || (!ownWriter && (reader.nativePlain or false) == true))
      && (!(reader.earlier or false) || (
        (reader.revision == earlierHistoryReaderRevision || reader.revision == earlierFrontierReaderRevision)
        && (reader.readSteps or false)
      ))
      && (!newPrimaryOwnWriter || (
        previousPrimary != null && reader.revision == originalPrimaryReaderProof.revision
      ))
      && (!rebasedPrimaryOwnWriter || (
        previousPrimary != null && reader.revision == rebasedOwnReaderProof.revision
      ))
      && (!(ordinaryPrimaryOwnWriter || ordinaryPrimaryViewer) || (
        lib.isDerivation savedRPackage && builtins.elem (toString savedRPackage) savedRPackages
      ))
      && (!(portalServing ? ordinaryPredecessors) || ordinaryPrimaryOwnWriter && ordinaryPredecessors != [ ])
      && (!(ordinaryWriterProof ? ordinaryReaders) || ordinaryPredecessors != [ ])
      && (ordinaryPredecessors == [ ] || (
        recoveryPackage == null && ordinaryWriterProof ? ordinaryReaders
        && builtins.isList ordinaryPredecessors
        && builtins.all validOrdinaryPredecessor ordinaryPredecessors
        && (let roots = map (pin: toString pin.package) ordinaryPredecessors;
            in roots == lib.unique roots && !builtins.elem (toString savedRPackage) roots)
        && (!ordinaryPrimaryOwnWriter || toString previousPrimary == toString (builtins.head ordinaryPredecessors).package)
        && (!ordinaryPrimaryOwnWriter || toString reader.package == ordinaryWriterProof.ordinaryReaders.own)
        && (!ordinaryPrimaryViewer || (
          (if ordinaryWriterProof.peerSelection or false then builtins.elem (toString primaryServingReader.package) [ peerReader activeReader prefixReader deferredReader pagingReader accountingReader pipelineReader peerTimerReader joinedRoomReader frontierReader ]
           else if ordinaryWriterProof.teamProvider or false then readsProviders
           else readsProviders || readsSelections || toString primaryServingReader.package == ordinaryWriterProof.ordinaryReaders.viewer)
          && (primaryServingReader.readSteps or false) && (primaryServingReader.sessionTiming or false)
        ))
      ))
      && (!ordinaryPrimaryOwnWriter || (
        reader.revision == ordinaryOwnReaderProof.revision
        && aServiceWriter != null
        && builtins.all (package: package != null) [
          standaloneAttach standaloneEnrollment standaloneManagedNew standaloneGatewayTurns
          nativeTeamPackage nativeTeamGoalsPackage nativeDirectPackage
        ]
      ))
      && (!ordinaryPrimaryViewer || (
        rebasedPrimaryViewer
        && primaryServingReader != null
        && validViewerReader rebasedViewerReaderProof savedRServingReader
        && toString savedRServingReader.package != toString primaryServingReader.package
        && toString savedRServingReader.package != toString savedNServingReader.package
        && toString savedRServingReader.package != toString reader.package
      ))
      && (!combinedRecoveryViewer || (
        recoverySelection.passiveReader.package.sourceRevision == lastingRecoveryReaderRevision
        && recoverySelection ? sourcePackages
        && portalServing ? updateHost
        && toString recoveryPackage != toString savedRPackage
        && builtins.all (ordinaryReader:
          toString recoverySelection.passiveReader.package != toString ordinaryReader.package
        ) [ reader primaryServingReader savedRServingReader savedNServingReader ]
      ))
      && (!rebasedPrimaryViewer || (
        primaryServingReader != null
        && validViewerReader viewerPrimaryReaderProof savedNServingReader
        && toString savedNServingReader.package != toString primaryServingReader.package
        && toString savedNServingReader.package != toString reader.package
      ))
      && (primaryServingReader == null || (
        primary != null
        && validViewerReader primaryReaderProof primaryServingReader
        && qualifiedRetainedReader
        && (reader.nativePlain or false) == true
        && toString primaryServingReader.package != toString reader.package
      ))
      && (reader == null || (
        (builtins.attrNames reader == [ "package" "revision" ]
          || (builtins.attrNames (builtins.removeAttrs reader (lib.optionals qualifiedRetainedReader [ "readSteps" "sessionTiming" "earlier" ]))
              == [ "nativePlain" "package" "revision" ]
            && reader.nativePlain == true && paired != null && (primary != null || previousPrimary != null)
            && builtins.isBool (reader.readSteps or false) && builtins.isBool (reader.sessionTiming or false)
            && builtins.isBool (reader.earlier or false)))
        && lib.isDerivation reader.package
        && builtins.match "[0-9a-f]{40}" reader.revision != null
        && (reader.package.sourceRevision or null) == reader.revision
      ))
    ) "portal serving requires one exact workspace, runtime and optional reviewed reader or selected pair";
    writeText "workspace-portal-serving.json" (builtins.toJSON ({
      schema = 1;
      inherit (portalServing) workspaceName workspaceRoot;
      runtimeRoot = toString portalServing.runtimePackage;
      reader = if reader == null then "" else "${reader.package}/bin/snajpagent";
    } // lib.optionalAttrs (portalServing.freshManagedNew or false) { freshManagedNew = true; }
      // lib.optionalAttrs (paired != null) { pairedPackage = toString paired; }
      // lib.optionalAttrs ownWriter { useOwnWriter = true; }
      // lib.optionalAttrs (primary != null) { primaryPackage = toString primary; }
      // lib.optionalAttrs (recoveryPackage != null) { recoveryPackage = toString recoveryPackage; }
      // lib.optionalAttrs (updatePackage != null) {
        updatePackage = toString (if retainedUpdateCLI == null then updatePackage else retainedUpdateCLI);
      }
      // lib.optionalAttrs (portalServing ? updateHost) {
        updateHost = "${portalServing.updateHost}/bin/workspace-snajpagent-update-host";
      }
      // lib.optionalAttrs (previousPrimary != null) { previousPrimaryPackage = toString previousPrimary; }));
  snajpagentRuntimeManifest = writeText "dev-workspace-snajpagent-runtime.json" (builtins.toJSON {
    schema = 1;
    host_launcher_contract = 1;
    launch_request_schema = 1;
    supervisor_protocol = 1;
  });
  # Validate the effective package here, including after a caller uses override.
  managedSessionPackage = lockedLinuxNative "managed session" snajpagentManagedSessionRevision;
  nativeTeamPackage = lockedLinuxNative "native Team" snajpagentNativeTeamRevision;
  nativeTeamGoalsPackage = lockedLinuxNative "native Team goals" snajpagentNativeTeamGoalsRevision;
  nativeDirectPackage = lockedLinuxNative "native direct subscription" snajpagentNativeDirectRevision;
  lastingRecoveryWriterRevision = "8e8ef2fae56a90ac33ac387b2c4603079dd4a09b";
  lastingRecoveryReaderRevision = "b96ad210236d75b5c06dc92677c16fb04b9c61fe";
  lastingRecoveryProof = {
    writer = "/nix/store/46k7qk9q65alahs16nvvzvsxx2d0njjy-snajpagent-0.99.9-8e8ef2fa";
    writerSHA256 = "684248eda4282f185fa35fa1bfd9b2524ba72da9c7712e5fa9dea7c093450b02";
    decoderSHA256 = "517c93d4c2c4712d9bec8f5be5a03d4b2517b5469036eaa49ad6c0943d60dbc5";
    ownReader = "/nix/store/lqsmlqnz856ywr4ncknljgfnl5d5gwzv-snajpagent-0.99.9-a1794748";
    passiveReader = "/nix/store/gvfpf6h153cx9f0nqwihjl7fpdlx6kwq-snajpagent-0.99.9-b96ad210";
    passiveReaderSHA256 = "9453f477c4d5ec8a8593c5eecdfa484637d6b3a5276b642acbbfb839bc4ecdfb";
  };
  recoveryReaderRevisions = {
    "${lastingRecoveryWriterRevision}" = lastingRecoveryReaderRevision;
    "c241cc855afcca9b3729ee65edcfbd1de4fa2bd7" = "ad9f7708577e7394db2a16f4f55287a0d11aa9de";
  };
  recoverySourceH = "/nix/store/apissamx13yn1waqccfdsrwga104wap2-dev-workspace-0.2.0";
  # The registered workspace names and roots stay in site inputs. Both roles
  # must agree on one measured pair of predecessors for the same lane.
  recoveryLanes = [
    {
      sources = [ recoverySourceH "/nix/store/sqjaycdfiwr8wkwcmh3wabs4kjqw21j6-dev-workspace-0.2.0" ];
      priorB = "/nix/store/ygwcrfhqzgd3n5a5ixd75a54ig615j38-dev-workspace-0.2.0";
      companion = "/nix/store/f8x84g40k7r6rrzl579wyxdmzdn5jl5w-dev-workspace-a-service-writer";
      runtime = "/nix/store/n8j73jgpzpv239kjmblp2bnis9j92xjl-dev-workspace-0.2.0";
      workspaceNameSHA256 = "8eea1b63533a76914a9306c81692d962a7e2db29c478dac96d4bc3ac2261bf4a";
      workspaceRootSHA256 = "8a2a555cb2f65b336ae8727305f7aaaac277dbdf66f266adde8c8af18bf12836";
    }
    {
      sources = [
        "/nix/store/w162mib3pki9ipmm7hq1sfdi1n08r74s-dev-workspace-0.2.0"
        "/nix/store/a2wp45sy951xp6rkv8dllj5gymzvyiax-dev-workspace-0.2.0"
      ];
      priorB = "/nix/store/nwxp0120n0898b4s9ry9vzm994qnpz2k-dev-workspace-0.2.0";
      companion = "/nix/store/p7hmn65wlfgzjhlyd22ixsi2qcimwm29-dev-workspace-a-service-writer";
      runtime = "/nix/store/k4cyrpi5mq3miki7izpiic9mqlv1sjli-dev-workspace-0.2.0";
      workspaceNameSHA256 = builtins.hashString "sha256" "fixture";
      workspaceRootSHA256 = "b5013468ccdefe99d050e108a68fe3c17dbccfaacb298146abc17b7377009f8f";
    }
  ];
  recoveryOwnerLane = lib.findFirst (lane:
    toString snajpagentRecoveryPriorB == lane.priorB
    && toString snajpagentRecoveryCompanion == lane.companion
  ) null recoveryLanes;
  recoveryViewerLane = lib.findFirst (lane:
    toString portalServing.pairedPackage == lane.priorB
    && toString portalServing.runtimePackage == lane.runtime
    && builtins.hashString "sha256" portalServing.workspaceName == lane.workspaceNameSHA256
    && builtins.hashString "sha256" (toString portalServing.workspaceRoot) == lane.workspaceRootSHA256
  ) null recoveryLanes;
  validRecoverySources = lane: proof:
    if proof ? sourcePackages then
      !(proof ? sourcePackage)
      && builtins.isList proof.sourcePackages
      && builtins.all lib.isDerivation proof.sourcePackages
      && lane != null
      && map toString proof.sourcePackages == lane.sources
    else
      !(proof ? sourcePackage)
      || (lib.isDerivation proof.sourcePackage && toString proof.sourcePackage == recoverySourceH);
  validSHA256 = value: builtins.isString value && builtins.match "[0-9a-f]{64}" value != null;
  validRecoveryReader = revision: reader:
    builtins.isAttrs reader && builtins.attrNames reader == [ "package" "sha256" ]
    && lib.isDerivation reader.package && (reader.package.sourceRevision or null) == revision
    && validSHA256 reader.sha256;
  validRoomRecovery = lane: proof:
    let
      writerRevision = proof.writer.sourceRevision or null;
      readerRevision =
        if builtins.isString writerRevision then recoveryReaderRevisions.${writerRevision} or null else null;
    in
    builtins.isAttrs proof
    && builtins.attrNames (builtins.removeAttrs proof [ "sourcePackage" "sourcePackages" ]) ==
      [ "decoderSHA256" "ownReader" "passiveReader" "writer" "writerSHA256" ]
    && validRecoverySources lane proof
    && lib.isDerivation proof.writer && readerRevision != null
    && validSHA256 proof.writerSHA256 && validSHA256 proof.decoderSHA256
    && validRecoveryReader "a17947484e2e88c959052ae3b2dc05c2a26ab9da" proof.ownReader
    && validRecoveryReader readerRevision proof.passiveReader
    && (writerRevision != lastingRecoveryWriterRevision || (
      proof ? sourcePackages
      && toString proof.writer == lastingRecoveryProof.writer
      && proof.writerSHA256 == lastingRecoveryProof.writerSHA256
      && proof.decoderSHA256 == lastingRecoveryProof.decoderSHA256
      && toString proof.ownReader.package == lastingRecoveryProof.ownReader
      && proof.ownReader.sha256 == ordinaryOwnReaderProof.sha256
      && toString proof.passiveReader.package == lastingRecoveryProof.passiveReader
      && proof.passiveReader.sha256 == lastingRecoveryProof.passiveReaderSHA256
    ))
    && builtins.length (lib.unique (map toString [ proof.writer proof.ownReader.package proof.passiveReader.package ])) == 3;
  recoveryOwner =
    if snajpagentRoomRecovery == null then null else
    assert lib.assertMsg (
      portalServing == null && managedSessionPackage != null && nativeTeamPackage != null
      && validRoomRecovery recoveryOwnerLane snajpagentRoomRecovery
      && (!(snajpagentRoomRecovery ? sourcePackages) || recoveryWorkerRoots)
      && usesCanonicalNative snajpagentRoomRecovery.writer
    ) "Room recovery requires the exact measured owner writer, decoder and two reader roles";
    snajpagentRoomRecovery;
  recoveryWorkerRoots = snajpagentRecoveryPriorB != null || snajpagentRecoveryCompanion != null;
  recoverySources =
    if recoveryOwner == null then [ ] else
    recoveryOwner.sourcePackages or (lib.optional (recoveryOwner ? sourcePackage) recoveryOwner.sourcePackage);
  recoverySourceWriterProofs = [
    nativeProofs."971f0d543f2f57be5fece21a7ee12e5d96af6906".sha256
    nativeProofs."80ab8c2930d75b7ae40be18dd1e0aeaf15aa491e".sha256
  ];
  recoveryPairManifest =
    if recoverySources == [ ] then null else
    writeText "dev-workspace-snajpagent-recovery-pair.json" (builtins.toJSON {
      schema = 2;
      sources = map toString recoverySources;
      reader = "${recoveryOwner.passiveReader.package}/bin/snajpagent";
    });
  # These proofs exercise real credential xattrs on the exact packaged native
  # executable outside the Nix sandbox. Each marker keeps its own proof.
  # Ordinary writer measurements alone confer no inherited capability.
  nativeProofs = {
    "2b177b849d910b9a2857a747448f402af13d73de" = {
      sha256 = "01ed3d0b531221ce4728c510bfaa6357c6fc82f254b3fa2a8a59064b53a3a5b3";
      teamFallback = true;
    };
    "3fd5bbef2f160f4ef6cde9072206de9b4bc63056" = {
      sha256 = "56fbe69519c300297319b99ddcb495318be8bd43087df15e8508ad93b7e520cf";
      teamFallback = true;
      directSubscription = true;
    };
    "013582ae032b62ecdecdeb9f47a594e400010930" = {
      sha256 = "206153dfdad41c803852b7dcf0fe5461da56433d971ee32c308a40ac49a3c1da";
      teamFallback = true;
      directSubscription = true;
      fixedPrimarySelection = true;
      fileContinuity = true;
    };
    "818e80c62557afc49fe7a10dd914990f54c2e908" = {
      sha256 = "40f4f8207e5384ea2327300bc33e623002e89494d3b0f430f4c2d83c43229ef7";
      teamFallback = true;
      directSubscription = true;
      fixedPrimarySelection = true;
      fileContinuity = true;
    };
    "f8710c27fc7670f363ef8105ebdccbb4d3d69639" = {
      sha256 = "5a1c448ffb345ddd3b7984a140972736d285e87aa41a3d1973fc7da43d8b2562";
      teamFallback = true;
      directSubscription = true;
      fixedPrimarySelection = true;
      fileContinuity = true;
    };
    "46b7c8b5d6d39e5191d648dd3e0067c010bfdfef" = {
      sha256 = "06c58e26a80d2067527d1ceda54b95c8a7482a256ca9efee22bc587dff16f629";
      teamFallback = true;
      directSubscription = true;
      fixedPrimarySelection = true;
      fileContinuity = true;
    };
    "4b807ecf82496e2460489300ac34350e788a5008" = {
      sha256 = "cd26f2132c86ad9e2fe5d3990483a91d0b6b350b01f983413a9a05c5e527e537";
      testStoreSHA256 = "b29494c7be66bdc10f0b9fea32ed75f1b3272cc9e895da56479678524abc44d4";
      teamFallback = true;
      directSubscription = true;
      fixedPrimarySelection = true;
      fileContinuity = true;
      wholeFork = true;
      wholeForkDirectV1 = true;
    };
    "80ab8c2930d75b7ae40be18dd1e0aeaf15aa491e" = {
      sha256 = "576f4bf307bae53acd06040f8fd381dfc4bd025eeacac94f56d4d09a8932dbc3";
      testStoreSHA256 = "495c76a62f8ee980f056dc65d97757000a5605818cb7b380fad17ef6660c9358";
      teamFallback = true;
      directSubscription = true;
      fixedPrimarySelection = true;
      fileContinuity = true;
      wholeFork = true;
      wholeForkDirectV1 = true;
    };
    "971f0d543f2f57be5fece21a7ee12e5d96af6906" = {
      sha256 = "0c25f0d216b43dc8204d86b852371c8b0340cdf9e22b5985bf51e65bc5eec8e1";
      testStoreSHA256 = "4facf8f4e1c8580142b46b18188170c750d4febcd70c46f8646e460cf9dd9b59";
      teamFallback = true;
      directSubscription = true;
      fixedPrimarySelection = true;
      fileContinuity = true;
      wholeFork = true;
      wholeForkDirectV1 = true;
    };
    "${newPrimaryWriterRevision}" = {
      sha256 = "bcd9a8ddc4fb8412a42c682eac5195623be2fa81bf8b59cf1327ecfd80ae785e";
      testStoreSHA256 = "cbf95f8d543a33b141ac6aac86a309138656acfb3b9b86c2b7fe2ee74b213dc5";
      teamFallback = true;
      directSubscription = true;
      fixedPrimarySelection = true;
      fileContinuity = true;
      wholeFork = true;
      wholeForkDirectV1 = true;
    };
    "${rebasedPrimaryWriterRevision}" = {
      sha256 = "4832a21fac162be99889698a089eac67773ffcf10a8edcd63c8bde62e2bc5f42";
      testStoreSHA256 = "3b7693b49f6b8d6ad5c62d86c4713a6c8918f94b40608825e21f288017f8c6fc";
      teamFallback = true;
      directSubscription = true;
      fixedPrimarySelection = true;
      fileContinuity = true;
      wholeFork = true;
      wholeForkDirectV1 = true;
    };
    "${ordinaryPrimaryWriterRevision}" = {
      sha256 = "a15896244fa4c84503c70c81712e5a0551a6e86509d408218cc34ae23f3fe28b";
      testStoreSHA256 = "1f370ea9e5d6f0e3a33d414f653c371b075ad676fe671cc213e4408316262870";
      teamFallback = true;
      fixedPrimarySelection = true;
      directSubscription = true;
      fileContinuity = true;
      wholeFork = true;
      wholeForkDirectV1 = true;
      roomRecovery = true;
      # The ordinary viewer proof is for this exact writer and reader pair.
      boundFailedDirect = true;
    };
    "4007e3928ebc4a248815b7f3af4d13d73a1cceb0" = {
      sha256 = "4d93dcef9fab035bade8a962845b70d5ee52bc5892064b7ed13f019036ee2ede";
      testStoreSHA256 = "6860c337d9db426f20c850075fd952eb8231c9ba3e84de798dc4d27979abbbd8";
      teamFallback = true;
      fixedPrimarySelection = true;
      directSubscription = true;
      fileContinuity = true;
      wholeFork = true;
      wholeForkDirectV1 = true;
      roomRecovery = true;
      boundFailedDirect = true;
      # Independently qualified for this writer in the same roles as S.
      ordinaryReaders = {
        own = "/nix/store/lqsmlqnz856ywr4ncknljgfnl5d5gwzv-snajpagent-0.99.9-a1794748";
        viewer = "/nix/store/05rw3a3xz0xmrhbd31bxrdwg062j05j3-snajpagent-0.99.9-ad9f7708";
      };
    };
    "5232b58bcc991adad6773734c16d9277be458704" = {
      sha256 = "40936c14d7beb782ffd533b9597dba33c60cec8ab2b8c7c0611982e7c4c481bf";
      testStoreSHA256 = "8023bcc4215e7b878c06f1573cb278be936ebfb6a7c6c8ac4358569d3f8242fc";
      teamFallback = true;
      fixedPrimarySelection = true;
      directSubscription = true;
      fileContinuity = true;
      wholeFork = true;
      wholeForkDirectV1 = true;
      roomRecovery = true;
      boundFailedDirect = true;
      # Task-capable writer qualified with both retained passive readers.
      ordinaryReaders = {
        own = "/nix/store/lqsmlqnz856ywr4ncknljgfnl5d5gwzv-snajpagent-0.99.9-a1794748";
        viewer = "/nix/store/05rw3a3xz0xmrhbd31bxrdwg062j05j3-snajpagent-0.99.9-ad9f7708";
      };
    };
    "8ac06ab1b4c867e4dbd4455118727f95ed6c833b" = {
      sha256 = "41b76897de9e284d752d3ee7536c4bfbcabb38ed0761f861bddabd3dc07d4933";
      testStoreSHA256 = "f8d621dc8b350372306c8bcd8e56913290fca10f8c0daa1646450a8d09f6d3ae";
      peerSelection = true;
      teamProvider = true;
      teamFallback = true;
      fixedPrimarySelection = true;
      directSubscription = true;
      fileContinuity = true;
      wholeFork = true;
      wholeForkDirectV1 = true;
      roomRecovery = true;
      boundFailedDirect = true;
      # Host tool v2 writer qualified with both retained passive readers.
      ordinaryReaders = {
        own = "/nix/store/lqsmlqnz856ywr4ncknljgfnl5d5gwzv-snajpagent-0.99.9-a1794748";
        viewer = "/nix/store/05rw3a3xz0xmrhbd31bxrdwg062j05j3-snajpagent-0.99.9-ad9f7708";
      };
    };
  };
  nativeProof =
    if managedSessionPackage == null then { }
    else (nativeProofs.${managedSessionPackage.sourceRevision} or { }) // lib.optionalAttrs (recoveryOwner != null) {
      sha256 = recoveryOwner.writerSHA256;
      testStoreSHA256 = recoveryOwner.decoderSHA256;
      # The reviewed staged Full proof includes the fixed lead and fallback.
      fixedPrimarySelection = true;
      teamFallback = true;
    };
  # Match the proof decoder built alongside the qualified native writer.
  nativeTeamTestStore =
    let package = if rebasedPrimaryOwnWriter || ordinaryPrimaryOwnWriter then managedSessionPackage else nativeTeamPackage;
    in if package == null || !(nativeProof ? testStoreSHA256) then null
    else package.overrideAttrs {
      pname = "snajpagent-writer-proof-test-store";
      buildFlags = [ "tests/test_store" ];
      installPhase = ''install -m0555 tests/test_store "$out"'';
      postInstall = "";
      dontFixup = true;
      doInstallCheck = false;
    };
  stageNativeTeamTestStore = directory: lib.optionalString (nativeTeamTestStore != null) ''
    # store_history resolves its own file path before looking for test_store.
    test -x ${nativeTeamTestStore}
    printf '%s  %s\n' '${nativeProof.testStoreSHA256}' '${nativeTeamTestStore}' | \
      ${coreutils}/bin/sha256sum --check
    mkdir "${directory}/tests"
    cp -R "$team_fixture_root/tests/." "${directory}/tests/"
    chmod -R u+w "${directory}/tests"
    ln -s ${nativeTeamTestStore} "${directory}/tests/test_store"
    team_fixture_root="${directory}"
  '';
  nativeTeamFallbackQualified = nativeTeamPackage != null
    && (nativeProof.teamFallback or false);
  nativeFileContinuityQualified = managedSessionPackage != null
    && (nativeProof.fileContinuity or false);
  nativeWholeForkQualified = managedSessionPackage != null
    && (nativeProof.wholeFork or false);
  nativeWholeForkDirectV1Qualified = nativeWholeForkQualified && nativeDirectPackage != null
    && (nativeProof.wholeForkDirectV1 or false);
  # Qualify the exact packaged writer with the fixed-primary fixture on the
  # host before recording its digest and proof, as for the other xattr cases.
  nativeTeamPrimarySelectionQualified = nativeTeamPackage != null
    && (nativeProof.fixedPrimarySelection or false);
  attachPackage =
    if standaloneAttach != null then standaloneAttach.package else managedSessionPackage;
  attachLocales = if standaloneAttach != null then standaloneAttach.glibcLocales else nativeLocales;
  enrollmentPackage =
    if standaloneEnrollment != null then standaloneEnrollment else managedSessionPackage;
  managedNewPackage =
    if standaloneManagedNew != null then standaloneManagedNew else managedSessionPackage;
  gatewayTurnsPackage =
    if standaloneGatewayTurns != null then standaloneGatewayTurns else managedSessionPackage;
  usesCanonicalNative =
    canonical:
    canonical == null
    || (
      lib.isDerivation snajpagentPackage
      && (snajpagentPackage.sourceRevision or null) == canonical.sourceRevision
      && snajpagentPackage.drvPath == canonical.drvPath
      && snajpagentPackage.outPath == canonical.outPath
      && toString snajpagentPackage == toString canonical
    );
  selectedNative =
    if attachPackage != null then attachPackage
    else if enrollmentPackage != null then enrollmentPackage
    else if managedNewPackage != null then managedNewPackage
    else snajpagentPackage;
  snajpagentExecutable = "${selectedNative}/bin/snajpagent";
  reviewAssets = import ./review-ui.nix {
    inherit buildNpmPackage lib git doCheck;
  };
  rubyChecks = import ./ruby-checks.nix {
    inherit
      bash
      coreutils
      git
      jq
      lib
      nodejs
      openssl
      openssh
      python3
      ruby
      runCommand
      src
      tmux
      util-linux
      ;
  };
  contractPython = python3.withPackages (pythonPackages: [ pythonPackages.jsonschema ]);
  piProviderJSON = if piProviderConfig == null then null else builtins.toJSON piProviderConfig;
  piModelJSON = if piModelConfig == null || !(piModelConfig.providers ? openai) then null
    else builtins.toJSON { providers.openai = piModelConfig.providers.openai; };
  piDirectModels = if piModelConfig == null || !(piModelConfig.providers ? openai-codex) then null
    else writeText "dev-workspace-pi-direct-models.json" (builtins.toJSON {
      providers.openai-codex = piModelConfig.providers.openai-codex;
    });
  piInitialProviderSelection = writeText "dev-workspace-pi-initial-provider-selection.json"
    ((builtins.toJSON { schema = 1; pi_initial_provider_selection = 2; }) + "\n");
  piDirectProviderCatalog = if piDirectProviderConfig == null then null
    else writeText "dev-workspace-pi-direct-providers.json" (builtins.toJSON piDirectProviderConfig);
  validProviderFallbackConfig = (import ./provider-fallback.nix { inherit lib; }) providerFallbackConfig;
  providerFallbackJSON = if providerFallbackConfig == null then null else writeText
    "dev-workspace-provider-fallback.json" (builtins.toJSON providerFallbackConfig);
  piModels =
    if piModelJSON == null then null else writeText "dev-workspace-pi-models.json" piModelJSON;
  validPiModelOverrides =
    overrides:
    builtins.isAttrs overrides
    && builtins.length (builtins.attrNames overrides) > 0
    && builtins.length (builtins.attrNames overrides) <= 16
    && builtins.all (
      name:
      let
        override = overrides.${name};
      in
      builtins.match "[A-Za-z0-9][A-Za-z0-9._/-]{0,254}" name != null
      && builtins.isAttrs override
      && builtins.attrNames override == [ "samplingParams" ]
      && builtins.isAttrs override.samplingParams
      && builtins.attrNames override.samplingParams == [ "parallel_tool_calls" ]
      && builtins.isBool override.samplingParams.parallel_tool_calls
    ) (builtins.attrNames overrides);
  validPiPhysicalModels =
    provider:
    let
      models = provider.models;
      ids = map (model: model.id or "") models;
    in
    builtins.isList models
    && builtins.length models > 0 && builtins.length models <= 16
    && builtins.length (lib.unique ids) == builtins.length ids
    && builtins.all (model:
      builtins.isAttrs model
      && builtins.attrNames model == [ "contextWindow" "id" "input" "name" "reasoning" "samplingParams" "thinkingLevelMap" ]
      && builtins.isString model.id && builtins.match "[A-Za-z0-9][A-Za-z0-9._/-]{0,254}" model.id != null
      && !(builtins.hasAttr model.id (provider.modelOverrides or {}))
      && builtins.isString model.name && model.name != ""
      && builtins.isInt model.contextWindow && model.contextWindow > 0 && model.contextWindow <= 2000000
      && model.reasoning == true && model.input == [ "text" "image" ]
      && model.samplingParams == { parallel_tool_calls = false; }
      && model.thinkingLevelMap == { off = null; minimal = null; low = "low"; medium = "medium"; high = "high"; xhigh = "xhigh"; max = "max"; }
    ) models;
  validPiModelConfig =
    piModelConfig == null
    || (
      builtins.isAttrs piModelConfig
      && builtins.attrNames piModelConfig == [ "providers" ]
      && builtins.isAttrs piModelConfig.providers
      && builtins.attrNames piModelConfig.providers != []
      && builtins.all (name: builtins.elem name [ "openai" "openai-codex" ]) (builtins.attrNames piModelConfig.providers)
      && (!(piModelConfig.providers ? openai) || (
        let gateway = piModelConfig.providers.openai;
        in builtins.isAttrs gateway
        && builtins.attrNames (builtins.removeAttrs gateway [ "modelOverrides" "models" ]) == [ "api" "baseUrl" ]
        && (!(gateway ? modelOverrides) || validPiModelOverrides gateway.modelOverrides)
        && (!(gateway ? models) || validPiPhysicalModels gateway)
        && gateway.api == "openai-responses"
        && builtins.isString gateway.baseUrl
        && builtins.stringLength piModelJSON <= 65536
      ))
      && (!(piModelConfig.providers ? openai-codex) || (
        let direct = piModelConfig.providers.openai-codex;
        in builtins.isAttrs direct
        && builtins.attrNames direct == [ "api" "baseUrl" "models" ]
        && direct.api == "openai-codex-responses"
        && direct.baseUrl == "https://chatgpt.com/backend-api"
        && validPiPhysicalModels direct
        && builtins.stringLength (builtins.toJSON direct) <= 65472
      ))
    );
  piProviderCatalog =
    if piProviderJSON == null then null else writeText "dev-workspace-pi-providers.json" piProviderJSON;
  validPiProviderConfig = config:
    config == null || (
      builtins.isAttrs config
      && builtins.attrNames config == [ "catalog" "default" "schema" ]
      && config.schema == 1
      && builtins.isAttrs config.catalog
      && builtins.isAttrs config.default
      && builtins.stringLength (builtins.toJSON config) <= 1048576
    );
  validActivationEnvironmentAliases =
    builtins.isList activationEnvironmentAliases
    &&
      builtins.length activationEnvironmentAliases
      == builtins.length (lib.unique activationEnvironmentAliases)
    && builtins.all (
      name:
      builtins.isString name
      && builtins.match "[A-Z][A-Z0-9_]*" name != null
      && name != "DEV_WORKSPACE_ACTIVATION"
    ) activationEnvironmentAliases;
  validUserNamespace =
    builtins.stringLength userNamespace <= 63
    && builtins.match "[a-z0-9][a-z0-9-]*" userNamespace != null;
  validRouterSocket =
    let
      components = lib.splitString "/" routerSocket;
    in
    lib.hasPrefix "/run/" routerSocket
    && lib.all (component: component != "" && component != "." && component != "..") (
      builtins.tail components
    );
  extensionCommands = extensions.commands or { };
  extensionSkills = extensions.skills or { };
  coreSkills = {
    dev-session-documentation = "${src}/skills/dev-session-documentation";
    dev-session-monitor = "${src}/skills/dev-session-monitor";
    update-codex-web = "${codexWebSrc}/skills/update-codex-web";
    update-dev-workspace-codex = "${src}/skills/update-dev-workspace-codex";
  };
  agentTeams = import ./agent-teams.nix {
    inherit
      lib
      teamConfig
      writeText
      ;
  };
  skills = coreSkills // extensionSkills;
  skillNamesUnique = builtins.intersectAttrs coreSkills extensionSkills == { };
  clusterProviders = extensions.clusterProviders or { };
  extensionsValid = builtins.all (
    name:
    builtins.elem name [
      "clusterProviders"
      "commands"
      "skills"
    ]
  ) (builtins.attrNames extensions);
  validName =
    name: builtins.stringLength name <= 63 && builtins.match "[a-z0-9][a-z0-9-]*" name != null;
  validTarget =
    value:
    (builtins.isString value || builtins.isPath value || lib.isDerivation value)
    && (
      let
        string = toString value;
      in
      builtins.hasContext string && lib.hasPrefix "${builtins.storeDir}/" string
    );
  commandNames = builtins.attrNames extensionCommands;
  skillNames = builtins.attrNames skills;
  providerNames = builtins.attrNames clusterProviders;
  providerPrograms = map (name: "${name}-devcluster") providerNames;
  allNamesValid = builtins.all validName (commandNames ++ skillNames ++ providerNames);
  extensionTargets =
    builtins.attrValues extensionCommands
    ++ builtins.attrValues skills
    ++ map (name: clusterProviders.${name}.command or "") providerNames;
  invalidTargets = builtins.filter (value: !validTarget value) extensionTargets;
  targetsValid = invalidTargets == [ ];
  programNames = commandNames ++ providerPrograms;
  programsValid =
    builtins.length programNames == builtins.length (lib.unique programNames)
    && builtins.all (
      name:
      !(builtins.elem name [
        "workspace-host"
        "workspace-portal"
        "dev-session"
      ])
    ) programNames;
  providersValid = builtins.all (
    name:
    let
      provider = clusterProviders.${name};
    in
    builtins.isAttrs provider
    &&
      builtins.attrNames provider == [
        "command"
        "label"
      ]
    && provider ? label
    && provider ? command
    && builtins.isString provider.label
    && provider.label != ""
    && builtins.stringLength provider.label <= 128
  ) providerNames;
  extensionCatalogData = {
    schema = 1;
    commands = map (name: {
      inherit name;
      path = toString extensionCommands.${name};
    }) commandNames;
    skills = map (name: {
      inherit name;
      path = toString skills.${name};
    }) skillNames;
    clusterProviders = map (name: {
      id = name;
      inherit (clusterProviders.${name}) label;
      command = toString clusterProviders.${name}.command;
    }) providerNames;
  };
  extensionCatalog = writeText "dev-workspace-extensions.json" (builtins.toJSON extensionCatalogData);
  coordinationData =
    if coordinationConfig == null then
      builtins.fromJSON (builtins.readFile ./coordination-empty.json)
    else
      coordinationConfig;
  coordinationCatalog = writeText "dev-workspace-coordination.json" (
    builtins.toJSON coordinationData
  );
  machineIdentityPolicy = writeText "dev-workspace-machine-identity-policy.json" (
    builtins.toJSON machineIdentityConfig
  );
  validCoordination =
    coordinationData.schema == 1
    &&
      builtins.attrNames coordinationData == [
        "adapters"
        "machines"
        "profileMachine"
        "repositories"
        "schema"
      ]
    && builtins.all (adapter: adapter.protocol == 1 && validTarget adapter.command) (
      builtins.attrValues coordinationData.adapters
    );
  integrationData =
    if integrationConfig == null then
      {
        schema = 1;
        recipes = { };
      }
    else
      integrationConfig;
  integrationCatalog = writeText "dev-workspace-integration.json" (builtins.toJSON integrationData);
  validIntegration =
    integrationData.schema == 1
    && builtins.all (
      name:
      builtins.elem name [
        "recipes"
        "refreshes"
        "schema"
      ]
    ) (builtins.attrNames integrationData)
    && builtins.all (recipe: recipe.protocol == 1 && validTarget recipe.command) (
      builtins.attrValues integrationData.recipes
    );
  packageConfiguration = writeText "dev-workspace-package.json" (
    builtins.toJSON {
      schema = 1;
      integration = {
        journalSchema = 1;
        certificationSchema = 1;
      };
      inherit activationEnvironmentAliases routerSocket userNamespace;
      agent_teams =
        if agentTeams.configured then
          {
            managed = true;
            metadata_schema = 1;
            catalog = {
              path = agentTeams.catalogPath;
              digest = agentTeams.catalogDigest;
              schema_version = teamConfig.schema_version;
            };
            capacity = teamConfig.capacity;
            native_capacity = {
              config_key = "agents.max_concurrent_threads_per_session";
              required_value = teamConfig.capacity.required_native_child_threads;
            };
            generator = agentTeams.generator;
            native_adapter = agentTeams.nativeAdapter;
            native_role_configs = agentTeams.nativeRoleConfigs;
            native_utility_configs = agentTeams.nativeUtilityConfigs;
          }
        else
          {
            managed = false;
          };
    }
  );
in
assert lib.assertMsg (
  !recoveryWorkerRoots || (
    recoveryOwner != null
    && lib.isDerivation snajpagentRecoveryPriorB
    && lib.isDerivation snajpagentRecoveryCompanion
    && toString snajpagentRecoveryPriorB != toString snajpagentRecoveryCompanion
  )
) "recovery worker tools require a non-serving recovery owner and both prior B and companion roots";
assert lib.assertMsg validActivationEnvironmentAliases
  "dev-workspace activation environment aliases must be unique uppercase names";
assert lib.assertMsg (usesCanonicalNative attachPackage)
  "snajpagent terminal attach requires the canonical locked native derivation and output";
assert lib.assertMsg (usesCanonicalNative enrollmentPackage)
  "snajpagent Codex enrollment requires the canonical locked native derivation and output";
assert lib.assertMsg (usesCanonicalNative managedNewPackage)
  "snajpagent managed New requires the canonical locked native derivation and output";
assert lib.assertMsg (
  managedSessionPackage == null || (verifyComposer codexWebSrc codexWebVersion && usesCanonicalNative managedSessionPackage)
) "snajpagent managed sessions require the qualified shared composer and canonical locked native output";
assert lib.assertMsg (
  nativeTeamPackage == null || (
    managedSessionPackage != null
    && nativeTeamPackage.drvPath == managedSessionPackage.drvPath
    && nativeTeamPackage.outPath == managedSessionPackage.outPath
    && usesCanonicalNative nativeTeamPackage
  )
) "snajpagent native Team requires the exact locked managed session executable";
assert lib.assertMsg (
  nativeTeamGoalsPackage == null || (
    nativeTeamPackage != null
    && nativeTeamGoalsPackage.drvPath == nativeTeamPackage.drvPath
    && nativeTeamGoalsPackage.outPath == nativeTeamPackage.outPath
  )
) "snajpagent native Team goals require the exact locked native Team executable";
assert lib.assertMsg (
  !(ordinaryPrimaryOwnWriter || ordinaryPrimaryViewer) || ordinaryWriterQualified
) "ordinary New requires measured writer, decoder and inherited native role proofs";
assert lib.assertMsg (
  nativeDirectPackage == null || (
    managedSessionPackage != null
    && nativeDirectPackage.drvPath == managedSessionPackage.drvPath
    && nativeDirectPackage.outPath == managedSessionPackage.outPath
    && (nativeProof.directSubscription or false)
  )
) "snajpagent native direct subscription requires a proved locked managed session executable";
assert lib.assertMsg (
  gatewayTurnsPackage == null || (managedNewPackage != null && usesCanonicalNative gatewayTurnsPackage)
) "snajpagent gateway turns require managed New with the canonical locked native derivation and output";
assert lib.assertMsg (validPiProviderConfig piProviderConfig)
  "dev-workspace piProviderConfig requires a schema-1 catalog/default object bounded to 1 MiB";
assert lib.assertMsg (validPiProviderConfig piDirectProviderConfig
  && ((piDirectProviderCatalog == null) == (piDirectModels == null))
  && (piDirectProviderCatalog == null || piProviderCatalog != null))
  "dev-workspace direct Pi requires a paired model configuration and separate schema-1 provider catalog";
assert lib.assertMsg validPiModelConfig
  "dev-workspace piModelConfig requires bounded built-in OpenAI Responses configurations";
assert lib.assertMsg validProviderFallbackConfig
  "dev-workspace providerFallbackConfig requires strict schema-1 rules with one transition and no effort override";
assert lib.assertMsg validUserNamespace
  "dev-workspace user namespace must be a lowercase identifier";
assert lib.assertMsg validRouterSocket
  "dev-workspace router socket must be an absolute path below /run";
assert lib.assertMsg agentTeams.valid
  "dev-workspace teamConfig must satisfy the version 4 agent-team catalog schema";
assert lib.assertMsg extensionsValid "dev-workspace extensions contain an unknown section";
assert lib.assertMsg skillNamesUnique
  "dev-workspace extension skills must not replace a built-in skill";
assert lib.assertMsg allNamesValid "dev-workspace extension names must be lowercase identifiers";
assert lib.assertMsg targetsValid
  "dev-workspace extension targets must be immutable Nix store references: ${builtins.toJSON (map toString invalidTargets)}";
assert lib.assertMsg programsValid "dev-workspace extension commands must not collide";
assert lib.assertMsg providersValid "dev-workspace cluster providers require label and command";
assert lib.assertMsg validCoordination
  "dev-workspace coordination catalog requires immutable protocol-1 adapters";
assert lib.assertMsg validIntegration "integration recipes require immutable protocol-1 commands";
buildGoModule ({
  pname = "dev-workspace";
  version = "0.2.0";

  inherit src doCheck;
  modRoot = "portal";
  vendorHash = "sha256-0IbjrRgs7KwuxXtfDz03+C6ywW1jluhkG2W336frUvk=";

  postPatch = ''
    expected=${lib.escapeShellArg codexWebVersion}
    module_file=portal/go.mod
    [ -f "$module_file" ] || module_file=go.mod
    ${bash}/bin/bash ${src}/nix/check-codex-web-pin.sh \
      "$module_file" "$expected" ${jq}/bin/jq
  '';

  preBuild = ''
    cp ${reviewAssets}/review-* internal/web/static/
  '';

  subPackages = [ "cmd/workspace-portal" ];
  ldflags = lib.optional (portalServing != null && portalServing ? startingModels)
    "-X github.com/aither64/dev-workspace/portal/internal/teamruntime.pairedStartingModels=${portalServing.startingModels}"
    ++ lib.optionals (servingReader != null && (servingReader.nativePlain or false)) (
    [ "-X main.portalServingNativePlainReader=${servingReader.package}/bin/snajpagent" ]
    ++ lib.optional (qualifiedRetainedReader || builtins.elem servingReader.revision [
      "77aeeb1c2f897df9fc4db22b975c969cb9f12ed8"
      "9c1ff32e7a488f4999b8d1265e05644bd9fc48fd"
      "a44e89b4c489a7cb8c06f9414b3d376988ee9357"
      "6969ef8c53016e900831a78876b18b34a4470688"
      "0e56d97ba9265b8e692bd1457b0891eaf182f58c"
      "fce8cadf93f0a74239ece1b052fae2e66fbee8b4"
    ]) "-X main.portalServingTimerDueReader=${servingReader.package}/bin/snajpagent"
    ++ lib.optional (qualifiedRetainedReader || builtins.elem servingReader.revision [
      "9c1ff32e7a488f4999b8d1265e05644bd9fc48fd"
      "a44e89b4c489a7cb8c06f9414b3d376988ee9357"
      "6969ef8c53016e900831a78876b18b34a4470688"
      "0e56d97ba9265b8e692bd1457b0891eaf182f58c"
      "fce8cadf93f0a74239ece1b052fae2e66fbee8b4"
    ]) "-X main.portalServingGoalFieldReader=${servingReader.package}/bin/snajpagent"
  ) ++ lib.optionals qualifiedRetainedReader (
    [ "-X main.portalServingRetainedReaderSHA256=${retainedReaderSHA256}" ]
    ++ lib.optional (servingReader.readSteps or false)
      "-X main.portalServingReadStepsReader=${servingReader.package}/bin/snajpagent"
    ++ lib.optional (servingReader.sessionTiming or false)
      "-X main.portalServingSessionTimingReader=${servingReader.package}/bin/snajpagent"
    ++ lib.optional (servingReader.earlier or false)
      "-X main.portalServingEarlierReader=${servingReader.package}/bin/snajpagent"
    ++ lib.optional ((servingReader.earlier or false) && servingReader.revision == earlierFrontierReaderRevision)
      "-X main.portalServingEarlierFrontierReader=${servingReader.package}/bin/snajpagent"
  ) ++ lib.optionals (primaryServingReader != null) (
    [ "-X main.portalServingPrimaryReader=${primaryServingReader.package}/bin/snajpagent" ]
    ++ lib.optionals (!ordinaryPrimaryViewer || (ordinaryWriterProof.boundFailedDirect or false)) [
      "-X main.portalServingBoundFailedDirectWriterSHA256=${primaryWriterProof.sha256}"
      "-X main.portalServingBoundFailedDirectReaderSHA256=${primaryReaderProof.sha256}"
    ]
    ++ lib.optional (primaryServingReader.readSteps or false)
      "-X main.portalServingPrimaryReadStepsReader=${primaryServingReader.package}/bin/snajpagent"
    ++ lib.optional (primaryServingReader.sessionTiming or false)
      "-X main.portalServingPrimarySessionTimingReader=${primaryServingReader.package}/bin/snajpagent"
  ) ++ lib.optionals rebasedPrimaryViewer (
    [
      "-X main.portalServingSavedNReader=${savedNServingReader.package}/bin/snajpagent"
      "-X main.portalServingSavedNFailedDirectWriterSHA256=${nativeProofs.${newPrimaryWriterRevision}.sha256}"
      "-X main.portalServingSavedNFailedDirectReaderSHA256=${viewerPrimaryReaderProof.sha256}"
    ]
    ++ lib.optional (savedNServingReader.readSteps or false)
      "-X main.portalServingSavedNReadStepsReader=${savedNServingReader.package}/bin/snajpagent"
    ++ lib.optional (savedNServingReader.sessionTiming or false)
      "-X main.portalServingSavedNSessionTimingReader=${savedNServingReader.package}/bin/snajpagent"
  ) ++ lib.optionals ordinaryPrimaryViewer (
    [
      "-X main.portalServingOrdinaryViewerReaderSHA256=${ordinaryViewerReaderProof.sha256}"
      "-X main.portalServingSavedRReader=${savedRServingReader.package}/bin/snajpagent"
      "-X main.portalServingSavedRFailedDirectWriterSHA256=${nativeProofs.${rebasedPrimaryWriterRevision}.sha256}"
      "-X main.portalServingSavedRFailedDirectReaderSHA256=${rebasedViewerReaderProof.sha256}"
    ]
    ++ lib.optional (savedRServingReader.readSteps or false)
      "-X main.portalServingSavedRReadStepsReader=${savedRServingReader.package}/bin/snajpagent"
    ++ lib.optional (savedRServingReader.sessionTiming or false)
      "-X main.portalServingSavedRSessionTimingReader=${savedRServingReader.package}/bin/snajpagent"
  ) ++ lib.optionals (ordinaryPrimaryOwnWriter || ordinaryPrimaryViewer) [
    "-X main.portalServingOrdinaryWriterSHA256=${ordinaryWriterProof.sha256}"
    "-X main.portalServingOrdinaryOwnReaderSHA256=${ordinaryOwnReaderProof.sha256}"
  ] ++ lib.optional (ordinaryPredecessorPins != null)
    "-X main.portalServingOrdinaryPredecessorFile=${ordinaryPredecessorPins}"
  ++ lib.optional (updatePackage != null) "-X main.portalServingUpdatePackage=${updatePackage}"
  ++ lib.optionals (updateRoomVerifier != null) [
    "-X main.portalServingUpdateRoomVerifier=${updateRoomVerifier.package}/bin/snajpagent"
    "-X main.portalServingUpdateRoomVerifierSHA256=${updateRoomVerifier.sha256}"
  ]
  ++ lib.optionals (recoverySelection != null) [
    "-X main.portalServingRecoveryPackage=${recoveryPackage}"
    "-X main.portalServingRecoveryWriterSHA256=${recoverySelection.writerSHA256}"
    "-X main.portalServingRecoveryIntervalReader=${recoverySelection.passiveReader.package}/bin/snajpagent"
    "-X main.portalServingRecoveryIntervalReaderSHA256=${recoverySelection.passiveReader.sha256}"
  ] ++ lib.optional (combinedRecoveryViewer && recoverySelection.writer.sourceRevision == lastingRecoveryWriterRevision)
    "-X main.portalServingRecoveryDurableSend=1";
  nativeBuildInputs = [ makeWrapper ];

  postInstall = ''
    mkdir -p "$out/libexec/workspace-portal" "$out/share/dev-workspace"
    echo 1 > "$out/share/dev-workspace/managed-monitors"
    ${lib.optionalString (snajpagentPackage != null) ''
      ln -s ${snajpagentExecutable} "$out/bin/snajpagent"
      install -Dm444 ${snajpagentRuntimeManifest} "$out/share/dev-workspace/snajpagent-runtime.json"
    ''}
    ${lib.optionalString (providerFallbackJSON != null) ''
      install -Dm444 ${providerFallbackJSON} "$out/share/dev-workspace/provider-fallback.json"
    ''}
    ln -s ${codex} "$out/libexec/codex"
    ln -s ${piWorker}/libexec/pi-runtime "$out/libexec/pi-runtime"
    install -Dm444 ${piRuntimeManifest} "$out/share/dev-workspace/pi-runtime.json"
    install -Dm444 ${piInitialProviderSelection} "$out/share/dev-workspace/pi-initial-provider-selection.json"
    install -Dm444 ${piWorker}/share/dev-workspace/pi-worker.json \
      "$out/share/dev-workspace/pi-worker.json"
    ${lib.optionalString (piModels != null) ''
      install -Dm444 ${piModels} "$out/share/dev-workspace/pi-models.json"
    ''}
    ${lib.optionalString (piProviderCatalog != null) ''
      install -Dm444 ${piProviderCatalog} "$out/share/dev-workspace/pi-providers.json"
    ''}
    ${lib.optionalString (piDirectProviderCatalog != null) ''
      install -Dm444 ${piDirectProviderCatalog} "$out/share/dev-workspace/pi-direct-providers.json"
      install -Dm444 ${piDirectModels} "$out/share/dev-workspace/pi-direct-models.json"
    ''}
    install -Dm444 ${codexModelCatalog} "$out/share/workspace-portal/codex-models.json"
    install -Dm755 ${src}/libexec/dev-session \
      "$out/libexec/workspace-portal/dev-session"
    install -Dm755 ${src}/libexec/workspace-host \
      "$out/libexec/workspace-host"
    install -Dm644 ${src}/libexec/workspace-profile-identity.rb \
      "$out/libexec/workspace-profile-identity.rb"
    install -Dm644 ${src}/libexec/workspace-maintenance.rb \
      "$out/libexec/workspace-maintenance.rb"
    for name in workspace-machine-identity workspace-coordination-claims workspace-coordination-claims-host workspace-coordination workspace-coordination-gc workspace-coordination-execution workspace-coordination-host workspace-coordination-command workspace-coordination-timing workspace-coordination-admission workspace-integration-certification workspace-integration-background workspace-integration-handoff workspace-integration; do
      install -Dm644 "${src}/libexec/$name.rb" "$out/libexec/$name.rb"
    done
    ln -s ../workspace-coordination.rb "$out/libexec/workspace-portal/workspace-coordination.rb"
    ln -s ../workspace-coordination-claims.rb "$out/libexec/workspace-portal/workspace-coordination-claims.rb"
    ln -s ../workspace-machine-identity.rb "$out/libexec/workspace-portal/workspace-machine-identity.rb"
    ln -s ../workspace-coordination-command.rb "$out/libexec/workspace-portal/workspace-coordination-command.rb"
    ln -s ../workspace-coordination-timing.rb "$out/libexec/workspace-portal/workspace-coordination-timing.rb"
    install -Dm644 ${src}/libexec/workspace-codex-providers.rb \
      "$out/libexec/workspace-codex-providers.rb"
    install -Dm644 ${src}/libexec/workspace-provider-sessions.rb \
      "$out/libexec/workspace-provider-sessions.rb"
    install -Dm644 ${src}/libexec/workspace-provider-bindings.rb \
      "$out/libexec/workspace-provider-bindings.rb"
    install -Dm644 ${src}/libexec/workspace-provider-admission.rb \
      "$out/libexec/workspace-provider-admission.rb"
    ln -s ../workspace-provider-admission.rb \
      "$out/libexec/workspace-portal/workspace-provider-admission.rb"
    ln -s ../workspace-profile-identity.rb \
      "$out/libexec/workspace-portal/workspace-profile-identity.rb"
    install -Dm644 ${src}/libexec/workspace-sensitive-sessions.rb "$out/libexec/workspace-sensitive-sessions.rb"
    ln -s ../workspace-sensitive-sessions.rb "$out/libexec/workspace-portal/workspace-sensitive-sessions.rb"
    install -Dm644 ${src}/libexec/workspace-auto-archive.rb \
      "$out/libexec/workspace-auto-archive.rb"
    ln -s ../workspace-auto-archive.rb \
      "$out/libexec/workspace-portal/workspace-auto-archive.rb"
    install -Dm644 ${src}/libexec/workspace-archive-check.rb "$out/libexec/workspace-archive-check.rb"
    ln -s ../workspace-archive-check.rb "$out/libexec/workspace-portal/workspace-archive-check.rb"
    install -Dm644 ${src}/libexec/workspace-archive-cleanup.rb \
      "$out/libexec/workspace-archive-cleanup.rb"
    ln -s ../workspace-archive-cleanup.rb \
      "$out/libexec/workspace-portal/workspace-archive-cleanup.rb"
    install -Dm644 ${src}/libexec/workspace-archive-recovery.rb \
      "$out/libexec/workspace-archive-recovery.rb"
    ln -s ../workspace-archive-recovery.rb \
      "$out/libexec/workspace-portal/workspace-archive-recovery.rb"
    for name in workspace-tracking-summaries workspace-source-checkout workspace-cleanup-permissions workspace-session-services workspace-session-backends workspace-session-fork workspace-start-options; do
      install -Dm644 "${src}/libexec/$name.rb" "$out/libexec/$name.rb"
      ln -s "../$name.rb" "$out/libexec/workspace-portal/$name.rb"
    done
    install -Dm644 ${src}/libexec/workspace-tracking-sync.rb \
      "$out/libexec/workspace-tracking-sync.rb"
    ln -s ../workspace-tracking-sync.rb \
      "$out/libexec/workspace-portal/workspace-tracking-sync.rb"
    install -Dm644 ${codexWebSrc}/test/codex_protocol_contract.py \
      "$out/share/workspace-portal/codex_web_protocol_contract.py"
    install -Dm644 ${src}/test/selected_protocol_contract.py \
      "$out/share/workspace-portal/codex_protocol_contract.py"
    install -Dm644 ${src}/test/workspace_protocol_contract.py \
      "$out/share/workspace-portal/workspace_protocol_contract.py"
    mkdir -p "$out/share/workspace-portal/codex"
    for source in ${codexWebSrc}/codex/*.go; do
      case "$source" in *_test.go) continue ;; esac
      install -m644 "$source" "$out/share/workspace-portal/codex/"
    done
    install -m644 ${codexWebSrc}/codex/ephemeral_policy.json \
      "$out/share/workspace-portal/codex/ephemeral_policy.json"
    ${contractPython}/bin/python3 "$out/share/workspace-portal/codex_protocol_contract.py" \
      --coverage-only "$out/share/workspace-portal/codex/client.go"
    install -Dm644 ${src}/portal/internal/session/runtime-contract.json \
      "$out/share/workspace-portal/runtime-contract.json"
    install -Dm644 ${extensionCatalog} "$out/share/dev-workspace/extensions.json"
    install -Dm644 ${integrationCatalog} "$out/share/dev-workspace/integration.json"
    install -Dm644 ${src}/nix/integration-contract.json "$out/share/dev-workspace/integration-contract.json"
    install -Dm644 ${coordinationCatalog} "$out/share/dev-workspace/coordination.json"
    ${
      if machineIdentityConfig != null then
        ''install -Dm644 ${machineIdentityPolicy} "$out/share/dev-workspace/machine-identity-policy.json"''
      else
        ''
          ${ruby}/bin/ruby -r "$out/libexec/workspace-coordination" -e '
            package = ARGV.fetch(0)
            catalog = WorkspaceCoordination::Catalog.new(package)
            policy = WorkspaceCoordination::MachinePolicy.new(package, catalog: catalog)
            File.write(File.join(package, "share/dev-workspace/machine-identity-policy.json"), JSON.generate(WorkspaceCoordination.canonical(policy.data)) + "\n")
          ' "$out"
        ''
    }
    install -Dm644 ${src}/nix/claim-contract.json "$out/share/dev-workspace/claim-contract.json"
    install -Dm644 ${src}/nix/machine-claim-contract.json "$out/share/dev-workspace/machine-claim-contract.json"
    install -Dm644 ${src}/nix/repository-claim-contract.json "$out/share/dev-workspace/repository-claim-contract.json"
    install -Dm644 ${src}/docs/coordination-legacy.md "$out/share/dev-workspace/coordination-legacy.md"
    install -Dm644 ${src}/docs/integration.md "$out/share/dev-workspace/integration.md"
    install -Dm644 ${src}/nix/coordination-contract.json "$out/share/dev-workspace/coordination-contract.json"
    install -Dm644 ${src}/docs/workspace-updates.md "$out/share/dev-workspace/workspace-updates.md"
    install -Dm644 ${src}/docs/coordination.md "$out/share/dev-workspace/coordination.md"
    install -Dm644 ${src}/docs/coordination-operations.md "$out/share/dev-workspace/coordination-operations.md"
    install -Dm644 ${packageConfiguration} "$out/share/dev-workspace/package.json"
    ${lib.optionalString agentTeams.configured ''
      install -Dm644 ${agentTeams.catalog} "$out/${agentTeams.catalogPath}"
    ''}
    ${lib.concatMapStringsSep "\n" (variant: ''
      install -Dm644 ${variant.source} "$out/${variant.path}"
    '') agentTeams.roleVariants}
    ${lib.optionalString (agentTeams.utilityVariant != null) ''
      install -Dm644 ${agentTeams.utilityVariant.source} \
        "$out/${agentTeams.utilityVariant.path}"
    ''}
    install -Dm644 ${src}/nix/systemd/workspace-* \
      -t "$out/share/systemd/user"
    substituteInPlace "$out/share/systemd/user/"workspace-*.service \
      --replace-fail '%h/.local/state/dev-workspaces/profile' \
      '%h/.local/state/${userNamespace}/profile'

    ${lib.concatMapStringsSep "\n" (name: ''
      ln -s ${lib.escapeShellArg (toString extensionCommands.${name})} \
        "$out/bin/${name}"
    '') commandNames}
    mkdir -p "$out/share/codex/skills"
    ${lib.concatMapStringsSep "\n" (name: ''
      ln -s ${lib.escapeShellArg (toString skills.${name})} \
        "$out/share/codex/skills/${name}"
    '') skillNames}
    ${lib.concatMapStringsSep "\n" (name: ''
      ln -s ${lib.escapeShellArg (toString clusterProviders.${name}.command)} \
        "$out/libexec/workspace-portal/${name}-devcluster"
    '') providerNames}

    substituteInPlace "$out/libexec/workspace-portal/dev-session" \
      --replace-fail '#!/usr/bin/env ruby' '#!${ruby}/bin/ruby'
    substituteInPlace "$out/libexec/workspace-host" \
      --replace-fail '#!/usr/bin/env ruby' '#!${ruby}/bin/ruby'

    runtimePath=${
      lib.makeBinPath [
        coreutils
        git
        ruby
        systemd
        tmux
      ]
    }
    wrapProgram "$out/libexec/workspace-portal/dev-session" \
      --prefix PATH : "$runtimePath"
    hostRuntimePath=${
      lib.makeBinPath [
        coreutils
        gh
        git
        nix
        openssh
        contractPython
        ruby
        systemd
        tmux
      ]
    }
    wrapProgram "$out/libexec/workspace-host" \
      --prefix PATH : "$hostRuntimePath"
    for command in workspace-host dev-session ${lib.concatStringsSep " " providerPrograms}; do
      makeWrapper "$out/libexec/workspace-host" "$out/bin/$command" \
        --set DEV_WORKSPACE_HOST_MODE "$command" \
        --set DEV_WORKSPACES_EXTENSION_CATALOG "$out/share/dev-workspace/extensions.json" \
        --set DEV_WORKSPACE_ACTIVATION_ALIASES \
          ${lib.escapeShellArg (lib.concatStringsSep ":" activationEnvironmentAliases)} \
        --set-default DEV_WORKSPACES_NAMESPACE ${lib.escapeShellArg userNamespace} \
        --set-default DEV_WORKSPACES_ROUTER_SOCKET ${lib.escapeShellArg routerSocket}
    done
    mkdir -p "$out/share/dev-workspace/session-tools"
    ln -s ../../../bin/dev-session "$out/share/dev-workspace/session-tools/dev-session"
  '';

  postFixup = ''
    mkdir -p "$TMPDIR/workspace"
    test -x "$out/bin/dev-session"
    test "$(readlink -f "$out/share/dev-workspace/session-tools/dev-session")" = "$out/bin/dev-session"
    test -x "$out/bin/workspace-host"
    test -f "$out/share/workspace-portal/runtime-contract.json"
    test -f "$out/share/dev-workspace/extensions.json"
    test -f "$out/share/dev-workspace/package.json"
    cmp ${piRuntimeManifest} "$out/share/dev-workspace/pi-runtime.json"
    cmp ${piInitialProviderSelection} "$out/share/dev-workspace/pi-initial-provider-selection.json"
    cmp ${piWorker}/share/dev-workspace/pi-worker.json "$out/share/dev-workspace/pi-worker.json"
    ${
      if piModels == null then
        ''
          test ! -e "$out/share/dev-workspace/pi-models.json"
        ''
      else
        ''
          cmp ${piModels} "$out/share/dev-workspace/pi-models.json"
          ${coreutils}/bin/chmod 444 "$out/share/dev-workspace/pi-models.json"
          test "$(${coreutils}/bin/stat -c %a "$out/share/dev-workspace/pi-models.json")" = 444
        ''
    }
    ${
      if piProviderCatalog == null then
        ''
          test ! -e "$out/share/dev-workspace/pi-providers.json"
        ''
      else
        ''
          cmp ${piProviderCatalog} "$out/share/dev-workspace/pi-providers.json"
          # stdenv makes outputs writable during fixupPhase.
          ${coreutils}/bin/chmod 444 "$out/share/dev-workspace/pi-providers.json"
          test "$(${coreutils}/bin/stat -c %a "$out/share/dev-workspace/pi-providers.json")" = 444
          "$out/bin/workspace-portal" pi-providers validate --package-root "$out"
        ''
    }
    ${lib.optionalString (piDirectProviderCatalog != null) ''
      cmp ${piDirectProviderCatalog} "$out/share/dev-workspace/pi-direct-providers.json"
      cmp ${piDirectModels} "$out/share/dev-workspace/pi-direct-models.json"
      ${coreutils}/bin/chmod 444 "$out/share/dev-workspace/pi-direct-providers.json" "$out/share/dev-workspace/pi-direct-models.json"
    ''}
    test -r "$out/libexec/pi-runtime/worker.mjs"
    ${ruby}/bin/ruby -I "$out/libexec/workspace-portal" -r workspace-session-backends -e \
      'abort "missing installed session backend helper" unless defined?(WorkspaceSessionBackends)'
    test "$(readlink "$out/libexec/workspace-portal/workspace-session-backends.rb")" = ../workspace-session-backends.rb
    (cd "$TMPDIR/workspace"; "$out/bin/workspace-host" coordination guide) > "$TMPDIR/installed-coordination-guide"
    grep -Fq '# Resource claims and session notifications' "$TMPDIR/installed-coordination-guide"
    grep -Fq '# Coordination operations and recovery' "$TMPDIR/installed-coordination-guide"
    test -x "$out/bin/workspace-portal"
    ${lib.optionalString (snajpagentPackage != null) ''
      test -x "$out/bin/snajpagent"
      test "$(readlink "$out/bin/snajpagent")" = ${snajpagentExecutable}
      ${ruby}/bin/ruby -r ${src}/libexec/workspace-snajpagent-host.rb - "$out" "$TMPDIR/workspace" <<'RUBY'
      package, workspace = ARGV
      instance = '11111111-1111-4111-8111-111111111111'
      request = WorkspaceSnajpagentHost::Request.new(JSON.generate({
        schema: 1, workspace: File.realpath(workspace), slug: '2026-09-03-candidate',
        session_incarnation: 'a' * 64, binding_revision: 1, instance_id: instance,
        request_id: '22222222-2222-4222-8222-222222222222', app_store_path: package
      }), instance)
      abort 'unexpected snajpagent supervisor entry point' unless request.executable == File.join(package, 'bin/workspace-portal')
      RUBY
      if "$out/bin/workspace-portal" snajpagent-runtime supervise >"$TMPDIR/snajpagent-supervise.log" 2>&1; then
        echo 'snajpagent supervisor accepted a missing launch request' >&2
        exit 1
      fi
      grep -F 'snajpagent supervisor launch identity mismatch' "$TMPDIR/snajpagent-supervise.log"

      fixture="$TMPDIR/snajpagent-login-status"
      mkdir -m700 "$fixture" "$fixture/dotdir" "$fixture/auth"
      mkdir -m755 "$fixture/dotdir/auth"
      cat >"$fixture/config.ini" <<'INI'
      [provider codex]
      auth = chatgpt
      base_url = https://chatgpt.com/backend-api/codex
      INI
      # Use the launcher's flag order. Local status checks the explicit empty
      # store without authenticating or contacting the provider.
      ${coreutils}/bin/env -i HOME="$fixture" SHELL=${bash}/bin/bash \
        "$out/bin/snajpagent" --dotdir "$fixture/dotdir" --config "$fixture/config.ini" \
        --auth-dir "$fixture/auth" login status >"$fixture/status"
      grep -Fx 'codex: chatgpt (not logged in)' "$fixture/status"
    ''}
    ${lib.optionalString (attachPackage != null) ''
      (
        set -e
        # A short directory keeps the fixture's Unix socket within sun_path.
        attach_tmp=$(${coreutils}/bin/mktemp -d /tmp/snajpagent-attach.XXXXXXXX)
        trap '${coreutils}/bin/rm -rf -- "$attach_tmp"' EXIT
        attach_test=${lib.escapeShellArg "${attachPackage.src}/tests/test_session_attach_fd.py"}
        printf '%s  %s\n' fcfcb2437331c71c49107a2ea40bd7b600326bf8d7c3339d79b5d239e2fbc119 "$attach_test" \
          | ${coreutils}/bin/sha256sum --check
        # timeout signals the process group, including any fixture child.
        ${coreutils}/bin/timeout --kill-after=5s 60s \
          ${coreutils}/bin/env -i HOME="$attach_tmp" TMPDIR="$attach_tmp" LC_ALL=C.UTF-8 \
          LOCALE_ARCHIVE=${attachLocales}/lib/locale/locale-archive \
          ${contractPython}/bin/python3 "$attach_test" "$out/bin/snajpagent"
        printf '%s\n' '{"schema":1,"terminal_fd_contract":1}' >"$attach_tmp/marker.json"
        install -Dm444 "$attach_tmp/marker.json" "$out/share/dev-workspace/snajpagent-terminal-attach.json"
      )
    ''}${lib.optionalString (enrollmentPackage != null) ''
      (
        set -eu
        umask 077
        shopt -s dotglob nullglob
        enrollment_tmp=$(${coreutils}/bin/mktemp -d "$TMPDIR/snajpagent-enrollment.XXXXXXXX")
        trap '${coreutils}/bin/rm -rf -- "$enrollment_tmp"' EXIT
        enrollment_home="$enrollment_tmp/home"
        enrollment_auth="$enrollment_tmp/auth"
        ${coreutils}/bin/mkdir -m700 "$enrollment_home" "$enrollment_auth"

        enrollment_inventory() {
          # Ignore access times. Include name, inode, metadata and link count.
          ${coreutils}/bin/stat -c '%n:%d:%i:%f:%h:%s:%y:%z' -- \
            "$enrollment_auth" "$enrollment_home" "$enrollment_auth"/* "$enrollment_home"/*
        }

        check_enrollment() {
          enrollment_inventory >"$enrollment_tmp/before" || return 1
          printf 'enrollment-v1 %s\n' "$1" >"$enrollment_tmp/expected" || return 1
          (
            ulimit -f 1 || exit 1
            exec ${coreutils}/bin/timeout --kill-after=1s 5s \
              ${coreutils}/bin/env -i HOME="$enrollment_home" TMPDIR="$enrollment_tmp" \
              "$out/bin/snajpagent" --internal-codex-enrollment-v1
          ) </dev/null >"$enrollment_tmp/stdout" 2>"$enrollment_tmp/stderr" || return 1
          test ! -s "$enrollment_tmp/stderr" || return 1
          cmp -s "$enrollment_tmp/expected" "$enrollment_tmp/stdout" || return 1
          enrollment_inventory >"$enrollment_tmp/after" || return 1
          cmp -s "$enrollment_tmp/before" "$enrollment_tmp/after"
        }

        check_enrollment absent 3<"$enrollment_auth" || exit 1
        # Synthetic method record from the native login storage fixture.
        expiry_ms=$(( ($(${coreutils}/bin/date +%s) + 3600) * 1000 ))
        printf '%s\n' \
          '{"kind":"chatgpt","base_url":"https://chatgpt.com/backend-api/codex",' \
          '"access_token":"stored-login-fixture-token","refresh_token":"enrollment-fixture-refresh",' \
          '"account_id":"enrollment-fixture-account",' \
          "\"expires_at_ms\":$expiry_ms}" >"$enrollment_tmp/record.json"
        ${coreutils}/bin/install -m600 "$enrollment_tmp/record.json" "$enrollment_auth/codex.chatgpt.json"
        check_enrollment valid 3<"$enrollment_auth" || exit 1
        cmp -s "$enrollment_tmp/record.json" "$enrollment_auth/codex.chatgpt.json"
        # An invalid descriptor is a semantic hold with a successful wire reply.
        check_enrollment unknown 3<&- || exit 1
        cmp -s "$enrollment_tmp/record.json" "$enrollment_auth/codex.chatgpt.json"

        printf '%s\n' '{"schema":1,"enrollment_contract":1}' >"$enrollment_tmp/marker.json"
        install -Dm444 "$enrollment_tmp/marker.json" "$out/share/dev-workspace/snajpagent-codex-enrollment.json"
      )
    ''}${lib.optionalString (managedNewPackage != null) ''
      (
        set -eu
        # Keep the fixture's Unix socket names within sun_path.
        new_tmp=$(${coreutils}/bin/mktemp -d /tmp/snajpagent-new.XXXXXXXX)
        trap '${coreutils}/bin/rm -rf -- "$new_tmp"' EXIT
        new_script=${./tests/snajpagent-managed-new.py}
        ${coreutils}/bin/timeout --kill-after=5s 30s \
          ${coreutils}/bin/env -i HOME="$new_tmp" TMPDIR="$new_tmp" LC_ALL=C.UTF-8 \
          LOCALE_ARCHIVE=${nativeLocales}/lib/locale/locale-archive \
          ${python3}/bin/python3 "$new_script" "$out/bin/snajpagent"
        if ! ${coreutils}/bin/timeout --kill-after=5s 40s \
          ${coreutils}/bin/env -i HOME="$new_tmp" TMPDIR="$new_tmp" LC_ALL=C.UTF-8 \
          LOCALE_ARCHIVE=${nativeLocales}/lib/locale/locale-archive \
          SNAJP_PACKAGE_PYTHON=${python3}/bin/python3 SNAJP_PACKAGE_SCRIPT="$new_script" \
          SNAJP_PACKAGE_BINARY="$out/bin/snajpagent" "$TMPDIR/snajpagent-managed-new-probe" \
          -test.run='^TestManagedNewPackageProtectedPage$' -test.v -test.timeout=35s \
          >"$new_tmp/readback.log" 2>&1; then
          cat "$new_tmp/readback.log" >&2
          exit 1
        fi
        grep -Fxq 'managed New protected page package proof passed' "$new_tmp/readback.log"
        printf '%s\n' '{"schema":1,"managed_new_contract":1}' >"$new_tmp/marker.json"
        install -Dm444 "$new_tmp/marker.json" "$out/share/dev-workspace/snajpagent-managed-new.json"
      )
    ''}${lib.optionalString (gatewayTurnsPackage != null) ''
      (
        set -eu
        test -f "$out/share/dev-workspace/snajpagent-managed-new.json"
        test "$(readlink "$out/bin/snajpagent")" = ${snajpagentExecutable}
        turns_tmp=$(${coreutils}/bin/mktemp -d /tmp/snajpagent-turns.XXXXXXXX)
        trap '${coreutils}/bin/rm -rf -- "$turns_tmp"' EXIT
        if ! ${coreutils}/bin/timeout --kill-after=5s 40s \
          ${coreutils}/bin/env -i HOME="$turns_tmp" TMPDIR="$turns_tmp" LC_ALL=C.UTF-8 \
          LOCALE_ARCHIVE=${nativeLocales}/lib/locale/locale-archive \
          SNAJP_PACKAGE_PYTHON=${python3}/bin/python3 SNAJP_PACKAGE_SCRIPT=${./tests/snajpagent-managed-new.py} \
          SNAJP_PACKAGE_BINARY="$out/bin/snajpagent" "$TMPDIR/snajpagent-managed-new-probe" \
          -test.run='^TestManagedNewPackageGatewayTurns$' -test.v -test.timeout=35s \
          >"$turns_tmp/proof.log" 2>&1; then
          cat "$turns_tmp/proof.log" >&2
          exit 1
        fi
        grep -Fxq 'gateway turns package proof passed' "$turns_tmp/proof.log"
        printf '%s\n' '{"schema":1,"gateway_turns_contract":1}' >"$turns_tmp/marker.json"
        install -Dm444 "$turns_tmp/marker.json" "$out/share/dev-workspace/snajpagent-gateway-turns.json"
      )
    ''}
    ${lib.optionalString (managedSessionPackage != null) ''
      (
        set -eu
        for marker in terminal-attach codex-enrollment managed-new gateway-turns; do
          test -f "$out/share/dev-workspace/snajpagent-$marker.json"
        done
        test "$(readlink "$out/bin/snajpagent")" = ${managedSessionPackage}/bin/snajpagent
        session_tmp=$(${coreutils}/bin/mktemp -d /tmp/snajpagent-session.XXXXXXXX)
        trap '${coreutils}/bin/rm -rf -- "$session_tmp"' EXIT
        if ! ${coreutils}/bin/timeout --kill-after=5s 60s \
          ${coreutils}/bin/env -i HOME="$session_tmp" TMPDIR="$session_tmp" LC_ALL=C.UTF-8 \
          LOCALE_ARCHIVE=${nativeLocales}/lib/locale/locale-archive \
          SNAJP_PACKAGE_PYTHON=${python3}/bin/python3 SNAJP_PACKAGE_SCRIPT=${./tests/snajpagent-managed-new.py} \
          SNAJP_PACKAGE_BINARY="$out/bin/snajpagent" "$TMPDIR/snajpagent-managed-new-probe" \
          -test.run='^TestManagedSessionPackage$' -test.v -test.timeout=55s \
          >"$session_tmp/proof.log" 2>&1; then
          cat "$session_tmp/proof.log" >&2
          exit 1
        fi
        grep -Fxq 'managed session package proof passed' "$session_tmp/proof.log"
        printf '%s\n' '{"schema":1,"managed_session_contract":1}' >"$session_tmp/marker.json"
        install -Dm444 "$session_tmp/marker.json" "$out/share/dev-workspace/snajpagent-managed-session.json"
      )
    ''}
    ${lib.optionalString (nativeTeamPackage != null) ''
      (
        set -eu
        test -f "$out/share/dev-workspace/snajpagent-managed-session.json"
        test "$(readlink "$out/bin/snajpagent")" = ${nativeTeamPackage}/bin/snajpagent
        team_tmp=$(${coreutils}/bin/mktemp -d /tmp/snajpagent-team.XXXXXXXX)
        trap '${coreutils}/bin/rm -rf -- "$team_tmp"' EXIT
        team_fixture_root=${lib.escapeShellArg (toString nativeTeamPackage.src)}
        ${stageNativeTeamTestStore "$team_tmp"}
        ${coreutils}/bin/timeout --kill-after=5s 90s \
          ${coreutils}/bin/env -i HOME="$team_tmp" TMPDIR="$team_tmp" LC_ALL=C.UTF-8 \
          LOCALE_ARCHIVE=${nativeLocales}/lib/locale/locale-archive \
          ${python3}/bin/python3 "$team_fixture_root/tests/test_managed_team_irc.py" "$out/bin/snajpagent"
        printf '%s\n' '{"schema":1,"native_team_contract":1}' >"$team_tmp/marker.json"
        install -Dm444 "$team_tmp/marker.json" "$out/share/dev-workspace/snajpagent-native-team.json"
      )
    ''}${lib.optionalString nativeTeamFallbackQualified ''
      (
        set -eu
        test -f "$out/share/dev-workspace/snajpagent-native-team.json"
        test "$(readlink "$out/bin/snajpagent")" = ${nativeTeamPackage}/bin/snajpagent
        test -f ${lib.escapeShellArg "${nativeTeamPackage.src}/tests/test_managed_team_fallback.py"}
        # Before updating the revision and digest, run this fixture against the
        # packaged executable outside the Nix build sandbox. It needs real xattrs.
        printf '%s  %s\n' '${nativeProof.sha256}' "$out/bin/snajpagent" | \
          ${coreutils}/bin/sha256sum --check
        fallback_marker="$out/share/dev-workspace/snajpagent-native-team-fallback.json"
        printf '%s\n' '{"schema":1,"native_team_fallback_contract":1}' >"$fallback_marker"
        chmod 0444 "$fallback_marker"
      )
    ''}${lib.optionalString (nativeTeamGoalsPackage != null) ''
      (
        set -eu
        test -f "$out/share/dev-workspace/snajpagent-managed-session.json"
        test -f "$out/share/dev-workspace/snajpagent-native-team.json"
        test "$(readlink "$out/bin/snajpagent")" = ${nativeTeamGoalsPackage}/bin/snajpagent
        goals_tmp=$(${coreutils}/bin/mktemp -d /tmp/snajpagent-goals.XXXXXXXX)
        trap '${coreutils}/bin/rm -rf -- "$goals_tmp"' EXIT
        team_fixture_root=${lib.escapeShellArg (toString nativeTeamGoalsPackage.src)}
        ${stageNativeTeamTestStore "$goals_tmp"}
        if ! ${coreutils}/bin/timeout --kill-after=5s 90s \
          ${coreutils}/bin/env -i HOME="$goals_tmp" TMPDIR="$goals_tmp" LC_ALL=C.UTF-8 \
          LOCALE_ARCHIVE=${nativeLocales}/lib/locale/locale-archive \
          ${python3}/bin/python3 "$team_fixture_root/tests/test_managed_team_irc.py" "$out/bin/snajpagent" goals \
          >"$goals_tmp/proof.log" 2>&1 ||
          ! grep -Fxq 'managed Team goal policy package proof passed' "$goals_tmp/proof.log"; then
          cat "$goals_tmp/proof.log" >&2
          exit 1
        fi
        printf '%s\n' '{"schema":1,"native_team_goals_contract":1}' >"$goals_tmp/marker.json"
        install -Dm444 "$goals_tmp/marker.json" "$out/share/dev-workspace/snajpagent-native-team-goals.json"
      )
    ''}${lib.optionalString (nativeDirectPackage != null) ''
      (
        set -eu
        test -f "$out/share/dev-workspace/snajpagent-managed-session.json"
        test "$(readlink "$out/bin/snajpagent")" = ${nativeDirectPackage}/bin/snajpagent
        test -f ${lib.escapeShellArg "${nativeDirectPackage.src}/tests/test_managed_team_fallback.py"}
        printf '%s  %s\n' '${nativeProof.sha256}' "$out/bin/snajpagent" | \
          ${coreutils}/bin/sha256sum --check
        direct_marker="$out/share/dev-workspace/snajpagent-native-direct.json"
        printf '%s\n' '{"schema":1,"native_direct_contract":1}' >"$direct_marker"
        chmod 0444 "$direct_marker"
      )
    ''}${lib.optionalString nativeFileContinuityQualified ''
      (
        set -eu
        test -f "$out/share/dev-workspace/snajpagent-managed-session.json"
        test "$(readlink "$out/bin/snajpagent")" = ${managedSessionPackage}/bin/snajpagent
        printf '%s  %s\n' '${nativeProof.sha256}' "$out/bin/snajpagent" | \
          ${coreutils}/bin/sha256sum --check
        marker="$out/share/dev-workspace/snajpagent-native-file-continuity.json"
        printf '%s\n' '{"schema":1,"native_file_continuity_contract":1}' >"$marker"
        chmod 0444 "$marker"
      )
    ''}${lib.optionalString nativeTeamPrimarySelectionQualified ''
      (
        set -eu
        test -f "$out/share/dev-workspace/snajpagent-native-team.json"
        printf '%s  %s\n' '${nativeProof.sha256}' "$out/bin/snajpagent" | \
          ${coreutils}/bin/sha256sum --check
        selection_marker="$out/share/dev-workspace/snajpagent-native-team-primary-selection.json"
        printf '%s\n' '{"schema":1,"native_team_primary_selection_contract":1}' >"$selection_marker"
        chmod 0444 "$selection_marker"
        ${lib.optionalString (nativeProof.teamProvider or false) ''
          provider_marker="$out/share/dev-workspace/snajpagent-native-team-provider.json"
          printf '%s\n' '{"schema":1,"native_team_provider_contract":1}' >"$provider_marker"
          chmod 0444 "$provider_marker"
        ''}${lib.optionalString (nativeProof.peerSelection or false) ''
          peer_marker="$out/share/dev-workspace/snajpagent-native-peer-selection.json"
          printf '%s\n' '{"schema":1,"native_peer_selection_contract":1}' >"$peer_marker"
          chmod 0444 "$peer_marker"
          printf '1\n' >"$out/share/dev-workspace/snajpagent-team-add-v2"
          chmod 0444 "$out/share/dev-workspace/snajpagent-team-add-v2"
          printf '2\n' >"$out/share/dev-workspace/snajpagent-team-add-resume"
          chmod 0444 "$out/share/dev-workspace/snajpagent-team-add-resume"
        ''}
      )
    ''}${lib.optionalString nativeWholeForkQualified ''
      (
        set -eu
        test -f "$out/share/dev-workspace/snajpagent-managed-session.json"
        test "$(readlink "$out/bin/snajpagent")" = ${managedSessionPackage}/bin/snajpagent
        printf '%s  %s\n' '${nativeProof.sha256}' "$out/bin/snajpagent" | \
          ${coreutils}/bin/sha256sum --check
        marker="$out/share/dev-workspace/snajpagent-native-whole-fork.json"
        printf '%s\n' '{"schema":1,"native_whole_fork_contract":3}' >"$marker"
        chmod 0444 "$marker"
        ${lib.optionalString nativeWholeForkDirectV1Qualified ''
          direct_v1_marker="$out/share/dev-workspace/snajpagent-native-whole-fork-direct-v1.json"
          printf '%s\n' '{"schema":1,"native_whole_fork_direct_v1_contract":1}' >"$direct_v1_marker"
          chmod 0444 "$direct_v1_marker"
        ''}
      )
    ''}${lib.optionalString ordinaryPrimaryOwnWriter ''
      test -f "$out/share/dev-workspace/snajpagent-managed-session.json"
      test -f "$out/share/dev-workspace/snajpagent-native-team.json"
      test -f "$out/share/dev-workspace/snajpagent-native-team-primary-selection.json"
      test -f "$out/share/dev-workspace/snajpagent-native-team-fallback.json"
      printf '%s  %s\n' '${ordinaryWriterProof.sha256}' "$out/bin/snajpagent" | \
        ${coreutils}/bin/sha256sum --check
      marker="$out/share/dev-workspace/snajpagent-room-recovery.json"
      printf '%s\n' '{"schema":1,"room_recovery_contract":1}' >"$marker"
      chmod 0444 "$marker"
    ''}
    ${lib.optionalString (recoveryOwner != null) ''
      test -f "$out/share/dev-workspace/snajpagent-managed-session.json"
      test -f "$out/share/dev-workspace/snajpagent-native-team.json"
      test -f "$out/share/dev-workspace/snajpagent-native-team-primary-selection.json"
      test -f "$out/share/dev-workspace/snajpagent-native-team-fallback.json"
      test -x ${nativeTeamTestStore}
      printf '%s  %s\n' \
        '${recoveryOwner.writerSHA256}' "$out/bin/snajpagent" \
        '${recoveryOwner.decoderSHA256}' '${nativeTeamTestStore}' \
        '${recoveryOwner.ownReader.sha256}' '${recoveryOwner.ownReader.package}/bin/snajpagent' \
        '${recoveryOwner.passiveReader.sha256}' '${recoveryOwner.passiveReader.package}/bin/snajpagent' | \
        ${coreutils}/bin/sha256sum --check
      ln -s ${nativeTeamTestStore} "$out/libexec/workspace-portal/snajpagent-recovery-decoder"
      ln -s ${recoveryOwner.ownReader.package}/bin/snajpagent "$out/libexec/workspace-portal/snajpagent-recovery-reader"
      ${lib.optionalString recoveryWorkerRoots ''
        recovery_prior_b=${lib.escapeShellArg (toString snajpagentRecoveryPriorB)}
        recovery_companion=${lib.escapeShellArg (toString snajpagentRecoveryCompanion)}
        test -x "$recovery_prior_b/bin/dev-session"
        test -x "$recovery_companion/libexec/a-service-writer-cli"
        ${jq}/bin/jq -e --arg b "$recovery_prior_b" \
          --slurpfile selection "$recovery_companion/libexec/selection.json" '
            keys == ["freshManagedNew","reader","runtimeRoot","schema","workspaceName","workspaceRoot"]
            and .schema == 1 and .freshManagedNew == true and .runtimeRoot != $b
            and $selection == [{runtime: .runtimeRoot, workspaceName: .workspaceName, workspaceRoot: .workspaceRoot}]
          ' "$recovery_prior_b/share/dev-workspace/portal-serving.json" >/dev/null
        ln -s "$recovery_prior_b" "$out/libexec/workspace-portal/recovery-prior-b"
        ln -s "$recovery_companion" "$out/libexec/workspace-portal/recovery-companion"
      ''}
      marker="$out/share/dev-workspace/snajpagent-room-recovery.json"
      printf '%s\n' '{"schema":1,"room_recovery_contract":1}' >"$marker"
      chmod 0444 "$marker"
      ${lib.optionalString (recoveryPairManifest != null) ''
        ${lib.concatStringsSep "\n" (lib.imap0 (index: source: ''
          source_markers='${source}/share/dev-workspace'
          printf '%s\n' '{"schema":1,"managed_session_contract":1}' | \
            cmp - "$source_markers/snajpagent-managed-session.json"
          printf '%s\n' '{"schema":1,"native_direct_contract":1}' | \
            cmp - "$source_markers/snajpagent-native-direct.json"
          printf '%s\n' '{"schema":1,"native_team_primary_selection_contract":1}' | \
            cmp - "$source_markers/snajpagent-native-team-primary-selection.json"
          printf '%s  %s\n' \
            '${builtins.elemAt recoverySourceWriterProofs index}' '${source}/bin/snajpagent' | \
            ${coreutils}/bin/sha256sum --check
        '') recoverySources)}
        install -Dm444 ${lib.escapeShellArg (toString recoveryPairManifest)} \
          "$out/share/dev-workspace/snajpagent-recovery-pair.json"
      ''}
    ''}
    cmp ${codexModelCatalog} "$out/share/workspace-portal/codex-models.json"
    test "$(sha256sum "$out/share/workspace-portal/codex-models.json" | cut -d' ' -f1)" = 6ee3502083c2d11d597e370823db0ea850a77c56b621d9ea07fff7e87214814a
    test "$(wc -c < "$out/share/workspace-portal/codex-models.json")" -eq 62432
    test "$("$out/libexec/codex/libexec/codex/bin/codex" --version)" = "codex-cli 0.180.0"
    mkdir -p "$TMPDIR/agent-team-state" "$TMPDIR/agent-team-workspace"
    printf '{"schema":1}\n' | ${coreutils}/bin/env -i PATH=/empty HOME="$TMPDIR" \
      "$out/bin/workspace-portal" agent-teams registration \
      --package-root "$out" \
      --state-root "$TMPDIR/agent-team-state" \
      --workspace "$TMPDIR/agent-team-workspace" \
      >"$TMPDIR/agent-team-registration.json"
    ${contractPython}/bin/python3 - "$TMPDIR/agent-team-registration.json" <<'PY'
    import json
    import re
    import sys

    with open(sys.argv[1], encoding="utf-8") as source:
        registration = json.load(source)
    assert set(registration) == {
        "argv", "digest", "policy", "required_native_child_threads", "schema", "states"
    }
    assert registration["schema"] == 1
    assert registration["policy"] == 1
    assert re.fullmatch(r"[0-9a-f]{64}", registration["digest"])
    assert isinstance(registration["argv"], list)
    assert isinstance(registration["states"], list) and registration["states"] == []
    assert 0 <= registration["required_native_child_threads"] <= 64
    PY
    ${lib.optionalString agentTeams.configured ''
      test -f "$out/${agentTeams.catalogPath}"
    ''}
    ${lib.concatMapStringsSep "\n" (variant: ''
      test -f "$out/${variant.path}"
    '') agentTeams.roleVariants}
    ${lib.optionalString (agentTeams.utilityVariant != null) ''
      test -f "$out/${agentTeams.utilityVariant.path}"
    ''}
    wrapped="$out/libexec/workspace-portal/.dev-session-wrapped"
    if ! head -n 1 "$wrapped" | grep -Eq '^#! */nix/store/'; then
      echo "wrapped helper has a non-store interpreter: $wrapped" >&2
      exit 1
    fi
    wrapped="$out/libexec/.workspace-host-wrapped"
    if ! head -n 1 "$wrapped" | grep -Eq '^#! */nix/store/'; then
      echo "wrapped helper has a non-store interpreter: $wrapped" >&2
      exit 1
    fi
    ${lib.concatMapStringsSep "\n" (name: ''
      test -x "$out/bin/${name}-devcluster"
      ${coreutils}/bin/env -i PATH=/empty HOME="$TMPDIR" \
        DEVCLUSTER_WORKSPACE="$TMPDIR/workspace" \
        "$out/bin/${name}-devcluster" --help >/dev/null
    '') providerNames}
    ${lib.concatMapStringsSep "\n" (name: ''
      test -f "$out/bin/${name}"
      test -x "$out/bin/${name}"
    '') commandNames}
    ${lib.concatMapStringsSep "\n" (name: ''
      test -d "$out/share/codex/skills/${name}"
    '') skillNames}
    ${coreutils}/bin/env -i PATH=/empty HOME="$TMPDIR" \
      "$out/libexec/workspace-portal/dev-session" --help >/dev/null
    ${coreutils}/bin/env -i PATH=/empty HOME="$TMPDIR" \
      "$out/bin/workspace-host" --help >/dev/null
    ${coreutils}/bin/env -i PATH=/empty HOME="$TMPDIR" \
      "$out/bin/dev-session" --help >/dev/null
    if ${coreutils}/bin/env -i PATH=/empty HOME="$TMPDIR" \
      DEV_WORKSPACE_ACTIVATION_ALIASES=HOSTILE_WORKSPACE_ACTIVATION \
      HOSTILE_WORKSPACE_ACTIVATION=1 \
      "$out/bin/workspace-host" _activate >"$TMPDIR/hostile-activation" 2>&1; then
      echo "ambient activation alias bypassed the packaged wrapper" >&2
      exit 1
    fi
    grep -q 'workspace activation is private' "$TMPDIR/hostile-activation"
    ${lib.optionalString (servingDeclaration != null) ''
      # Use the product unit's ordinary dependencies and shutdown behavior.
      # Publish the unit for only the declared instance, outside the template
      # directory scanned by ordinary profile installation.
      ${lib.optionalString ((portalServing.historyReader or null) != null) ''
        if [ "${portalServing.historyReader.package}/bin/snajpagent" -ef "${portalServing.runtimePackage}/bin/snajpagent" ]; then
          echo 'portal serving requires a passive reader distinct from the original native writer' >&2
          exit 1
        fi
      ''}
      ${lib.optionalString qualifiedRetainedReader ''
        printf '%s  %s\n' '${retainedReaderSHA256}' '${servingReader.package}/bin/snajpagent' | \
          ${coreutils}/bin/sha256sum --check
      ''}
      ${lib.optionalString newPrimaryOwnWriter ''
        printf '%s  %s\n' '${originalPrimaryReaderProof.sha256}' '${servingReader.package}/bin/snajpagent' | \
          ${coreutils}/bin/sha256sum --check
      ''}
      ${lib.optionalString (rebasedPrimaryOwnWriter || ordinaryPrimaryOwnWriter) ''
        printf '%s  %s\n' '${nativeProof.testStoreSHA256}' '${nativeTeamTestStore}' | \
          ${coreutils}/bin/sha256sum --check
      ''}
      ${lib.optionalString (primaryServingReader != null) ''
        printf '%s  %s\n' \
          '${primaryReaderProof.sha256}' '${primaryServingReader.package}/bin/snajpagent' \
          '${primaryWriterProof.sha256}' '${primaryPackage}/bin/snajpagent' | \
          ${coreutils}/bin/sha256sum --check
      ''}
      ${lib.optionalString (previousPrimary != null || primaryPackage != null) ''
        bash ${./portal-serving-predecessors.sh} ${jq}/bin/jq ${servingDeclaration} "$out" ${lib.escapeShellArgs (
          [
            (if primaryPackage == null then "" else toString primaryPackage)
            (if previousPrimary == null then "" else toString previousPrimary)
            (if primaryServingReader == null then "" else "${primaryServingReader.package}/bin/snajpagent")
            originalPrimaryReaderProof.sha256
          ] ++ lib.optionals (rebasedPrimaryOwnWriter || rebasedPrimaryViewer || ordinaryPrimaryOwnWriter) [
            nativeProofs.${rebasedPrimaryWriterRevision}.sha256
            rebasedOwnReaderProof.sha256
            nativeProofs.${newPrimaryWriterRevision}.sha256
            nativeProofs."971f0d543f2f57be5fece21a7ee12e5d96af6906".sha256
            nativeProofs."80ab8c2930d75b7ae40be18dd1e0aeaf15aa491e".sha256
            nativeProofs."f8710c27fc7670f363ef8105ebdccbb4d3d69639".sha256
            (if savedNServingReader == null then "" else "${savedNServingReader.package}/bin/snajpagent")
            viewerPrimaryReaderProof.sha256
          ] ++ lib.optionals (ordinaryPrimaryOwnWriter || ordinaryPrimaryViewer) [
            (toString savedRPackage)
            ordinaryWriterProof.sha256
            ordinaryOwnReaderProof.sha256
            (if savedRServingReader == null then "" else "${savedRServingReader.package}/bin/snajpagent")
            rebasedViewerReaderProof.sha256
          ] ++ lib.optional (ordinaryPredecessorPins != null) (toString ordinaryPredecessorPins)
        )}
      ''}
      ${lib.optionalString (recoverySelection != null) ''
        test -f '${recoveryPackage}/share/dev-workspace/snajpagent-room-recovery.json'
        ${lib.optionalString combinedRecoveryViewer ''
          ${jq}/bin/jq -e --arg reader '${recoverySelection.passiveReader.package}/bin/snajpagent' \
            '.reader == $reader' '${recoveryPackage}/share/dev-workspace/snajpagent-recovery-pair.json' >/dev/null
        ''}
        test '${recoverySelection.writer}/bin/snajpagent' -ef '${recoveryPackage}/bin/snajpagent'
        printf '%s  %s\n' \
          '${recoverySelection.writerSHA256}' '${recoveryPackage}/bin/snajpagent' \
          '${recoverySelection.decoderSHA256}' '${recoveryPackage}/libexec/workspace-portal/snajpagent-recovery-decoder' \
          '${recoverySelection.ownReader.sha256}' '${recoveryPackage}/libexec/workspace-portal/snajpagent-recovery-reader' \
          '${recoverySelection.passiveReader.sha256}' '${recoverySelection.passiveReader.package}/bin/snajpagent' | \
          ${coreutils}/bin/sha256sum --check
      ''}
      ${if legacyPrimary == null then ''
        install -Dm444 ${servingDeclaration} "$out/share/dev-workspace/portal-serving.json"
      '' else ''
        ${jq}/bin/jq -c --arg legacy '${legacyPrimary}' '.primaryPackage = $legacy' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving.json"
        ${if (updatePackage.priorCLI or null) == null then ''
          install -Dm444 ${servingDeclaration} "$out/share/dev-workspace/portal-serving-current.json"
          ln -s ${updatePackage} "$out/share/dev-workspace/snajpagent-update-active"
        '' else ''
          ${jq}/bin/jq -c --arg prior '${updatePackage.priorCLI.primary}' '.primaryPackage = $prior' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-current.json"
          ln -s ${updatePackage.priorCLI.target} "$out/share/dev-workspace/snajpagent-update-active"
          ${if (updatePackage.selectedCLI or null) == null then ''
            install -Dm444 ${servingDeclaration} "$out/share/dev-workspace/portal-serving-selected.json"
            ln -s ${updatePackage} "$out/share/dev-workspace/snajpagent-update-selected"
          '' else ''
            ${jq}/bin/jq -c --arg prior '${updatePackage.selectedCLI.primary}' '.primaryPackage = $prior' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-selected.json"
            ln -s ${updatePackage.selectedCLI.target} "$out/share/dev-workspace/snajpagent-update-selected"
            ${if (updatePackage.latestCLI or null) == null then ''
              install -Dm444 ${servingDeclaration} "$out/share/dev-workspace/portal-serving-latest.json"
              ln -s ${updatePackage} "$out/share/dev-workspace/snajpagent-update-latest"
            '' else ''
              # Detached CLIs resolve the declaration they shipped with.
              # Keep each pair together when the viewer advances.
              ${jq}/bin/jq -c --arg prior '${updatePackage.latestCLI.primary}' '.primaryPackage = $prior' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-latest.json"
              ln -s ${updatePackage.latestCLI.target} "$out/share/dev-workspace/snajpagent-update-latest"
              ${lib.optionalString ((updatePackage.liveCLI or null) != null) ''
                ${jq}/bin/jq -c --arg prior '${updatePackage.liveCLI.primary}' --arg target '${updatePackage.liveCLI.target}' '.primaryPackage = $prior | .updatePackage = $target' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-live.json"
              ''}
              ${jq}/bin/jq -c --arg target '${updatePackage}' '.updatePackage = $target' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-viewer.json"
              ${lib.optionalString ((updatePackage.viewerCLI or null) != null) ''
                # Earlier detached CLIs use the viewer declaration to
                # authenticate their original primary and update target.
                mv "$out/share/dev-workspace/portal-serving-viewer.json" "$out/share/dev-workspace/portal-serving-active.json"
                ${lib.optionalString ((updatePackage.activeCLI or null) != null) ''
                  mv "$out/share/dev-workspace/portal-serving-active.json" "$out/share/dev-workspace/portal-serving-primary.json"
                  ${jq}/bin/jq -c --arg prior '${updatePackage.activeCLI.primary}' --arg target '${updatePackage.activeCLI.target}' '.primaryPackage = $prior | .updatePackage = $target' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-active.json"
                  ${lib.optionalString ((updatePackage.primaryCLI or null) != null) ''
                    mv "$out/share/dev-workspace/portal-serving-primary.json" "$out/share/dev-workspace/portal-serving-room.json"
                    ${jq}/bin/jq -c --arg prior '${updatePackage.primaryCLI.primary}' --arg target '${updatePackage.primaryCLI.target}' '.primaryPackage = $prior | .updatePackage = $target' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-primary.json"
                    ${lib.optionalString ((updatePackage.roomCLI or null) != null) ''
                      mv "$out/share/dev-workspace/portal-serving-room.json" "$out/share/dev-workspace/portal-serving-join.json"
                      ${jq}/bin/jq -c --arg prior '${updatePackage.roomCLI.primary}' --arg target '${updatePackage.roomCLI.target}' '.primaryPackage = $prior | .updatePackage = $target' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-room.json"
                      ${lib.optionalString ((updatePackage.joinCLI or null) != null) ''
                        mv "$out/share/dev-workspace/portal-serving-join.json" "$out/share/dev-workspace/portal-serving-replay.json"
                        ${jq}/bin/jq -c --arg prior '${updatePackage.joinCLI.primary}' --arg target '${updatePackage.joinCLI.target}' '.primaryPackage = $prior | .updatePackage = $target' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-join.json"
                      ''}
                    ''}
                  ''}
                ''}
                ${jq}/bin/jq -c --arg prior '${updatePackage.viewerCLI.primary}' --arg target '${updatePackage.viewerCLI.target}' '.primaryPackage = $prior | .updatePackage = $target' ${servingDeclaration} > "$out/share/dev-workspace/portal-serving-viewer.json"
              ''}
            ''}
          ''}
        ''}
      ''}
      ${lib.optionalString (ordinaryPredecessorPins != null) ''
        install -Dm444 ${ordinaryPredecessorPins} "$out/share/dev-workspace/portal-serving-ordinary-predecessors.json"
      ''}
      ${lib.optionalString (updatePackage != null) ''
        ${lib.optionalString (retainedUpdateCLI != null) ''
          ln -s ${if retainedUpdateLink == null then updatePackage else retainedUpdateLink} "$out/share/dev-workspace/snajpagent-update-target"
          ln -s ${if legacyPrimary == null then updatePackage else updatePackage.previousTarget} "$out/share/dev-workspace/snajpagent-update-current"
        ''}
        test ! -e "${updatePackage}/share/dev-workspace/portal-serving.json"
        test -f "${updatePackage}/share/dev-workspace/snajpagent-update.json"
        test -x "${updatePackage}/bin/workspace-portal"
        test -x "${updatePackage}/bin/dev-session"
      ''}
      ${lib.optionalString (portalServing ? updateHost) ''
        test -x "${portalServing.updateHost}/bin/workspace-snajpagent-update-host"
        test -f "${portalServing.updateHost}/share/dev-workspace/snajpagent-update-policy.json"
      ''}
      ${lib.optionalString (aServiceWriter != null) ''
        companion=${lib.escapeShellArg (toString aServiceWriter)}
        ${jq}/bin/jq -e \
          --arg runtime ${lib.escapeShellArg (toString portalServing.runtimePackage)} \
          --arg name ${lib.escapeShellArg portalServing.workspaceName} \
          --arg root ${lib.escapeShellArg portalServing.workspaceRoot} \
          '. == {runtime: $runtime, workspaceName: $name, workspaceRoot: $root}' \
          "$companion/libexec/selection.json" >/dev/null
        test -x "$companion/libexec/a-service-writer-cli"
        ln -s "$companion/libexec/a-service-writer-cli" "$out/libexec/workspace-portal/a-service-writer-cli"
      ''}
      servingUnit="$out/share/dev-workspace/portal-serving/workspace-portal@${portalServing.workspaceName}.service"
      install -Dm644 "$out/share/systemd/user/workspace-portal@.service" "$servingUnit"
      substituteInPlace "$servingUnit" --replace-fail \
        '%h/.local/state/${userNamespace}/profile/bin/workspace-host run-portal %i' \
        "$out/bin/workspace-portal-serving run-selected-portal %i"
      mv "$out/bin/workspace-host" "$out/bin/workspace-portal-serving"
    ''}
  '';

  passthru = {
    rubyChecks = rubyChecks.checks // {
      ruby-verification = rubyChecks.all;
      ruby-essential-verification = rubyChecks.essential;
    };
  } // lib.optionalAttrs (recoveryOwner != null) { roomRecovery = recoveryOwner; }
    // lib.optionalAttrs ordinaryPrimaryOwnWriter {
      ordinaryNewReplay = {
        writer = managedSessionPackage;
        decoder = nativeTeamTestStore;
      };
      ordinaryNewSavedR = savedRPackage;
      ordinaryNewWriterRevision = ordinarySelectionRevision;
      ordinaryNewPredecessors = ordinaryPredecessors;
    };

  meta = {
    description = "Persistent development workspaces backed by Codex App Server";
    mainProgram = "workspace-portal";
    platforms = lib.platforms.linux;
  };
} // lib.optionalAttrs doCheck {
  nativeCheckInputs = [
    bash
    coreutils
    git
    jq
    nodejs
    playwright-test
    openssl
    openssh
    contractPython
    ruby
    tmux
    util-linux
  ];

  preCheck = ''
    # Browserless APIRequestContext controls run in the ordinary Go check.
    export NODE_PATH="${playwright-test}/lib/node_modules"
  '';

  checkPhase = ''
    runHook preCheck
    export HOME="$TMPDIR/home"
    export LANG=C.UTF-8
    export LC_ALL=C.UTF-8
    export SHELL=${bash}/bin/bash
    export TMUX_TMPDIR="$TMPDIR/tmux"
    export DEV_SESSION_SKIP_REAL_TMUX_TESTS=1
    mkdir -p "$HOME" "$TMUX_TMPDIR"
    ${bash}/bin/bash ../test/codex_web_pin_test.sh \
      ../nix/check-codex-web-pin.sh ${jq}/bin/jq \
      ${lib.escapeShellArg codexWebVersion}
    ${contractPython}/bin/python3 ${codexWebSrc}/test/codex_protocol_contract.py \
      --coverage-only ${codexWebSrc}/codex/client.go
    go test -json -timeout=15m ./...
    node --check internal/web/static/app.js
    node --check internal/web/static/tasks.js
    node --test ../test/creation_acceptance_browser_test.cjs
    node --test internal/web/read_cycle_browser_test.cjs
    node --check internal/web/static/session-attention-store.js
    node --check internal/web/static/session-attention.js
    node --check internal/web/static/browser-notifications.js
    node --check internal/web/static/notification-worker.js
    node --test internal/web/attention_browser_test.cjs
    node --check internal/web/static/coordination.js
    node --test internal/web/coordination_browser_test.cjs
    node --test internal/web/resources_browser_test.cjs
    node --check internal/web/static/codex-providers.js
    node --test internal/web/codex_providers_browser_test.cjs
    node --check internal/web/static/repository-review.js
    node --check internal/web/static/source-file.js
    node --check internal/web/static/review-editor.js
    runHook postCheck
  '';

} // lib.optionalAttrs (managedNewPackage != null) {
  postBuild = ''
    go test -mod=vendor -tags snajpagent_managed_new_package -c \
      -o "$TMPDIR/snajpagent-managed-new-probe" ./internal/snajpruntime/history
  '';
})
