# The supervisor runs from the detached package. Workers use its CLI
# to find the matching viewer. Leave the primary and New unchanged.
{
  lib,
  writeText,
  writeShellApplication,
  coreutils,
  python3,
  openssl,
  application,
  primary,
  reader,
  sources,
  previousUpdates ? [ ],
  previousPrimary ? null,
  modelProfiles ? null,
}:
let
  writer = import ./snajpagent-update-writer.nix { inherit (primary.ordinaryNewReplay) writer; };
  roomVerifier = import ./snajpagent-room-verifier.nix { inherit writer; };
  roots = map toString sources;
  ordered = builtins.filter (root: !(builtins.elem root predecessors)) roots;
  predecessors = map (pin: toString pin.package) primary.ordinaryNewPredecessors;
  offers = writeText "snajpagent-team-models.json" (builtins.toJSON (map (profile: {
    inherit (profile) provider;
    models = map (row: { id = row.model; inherit (row) efforts; }) profile.models;
  }) modelProfiles));
  marker = writeText "snajpagent-update.json" (builtins.toJSON {
    schema = 3;
    primary = toString primary;
    reader = "${reader}/bin/snajpagent";
    sources = roots;
  });
in
assert lib.assertMsg (
  roots != [ ] && lib.unique roots == roots
  && builtins.length roots <= 32 && (previousPrimary != null || builtins.length previousUpdates < builtins.length roots)
  && (previousPrimary == null || (
    previousUpdates != [ ] && lib.last roots == toString previousPrimary &&
    builtins.head predecessors == toString previousPrimary
  ))
  && lib.all (root: builtins.elem root predecessors || builtins.elem root (map toString previousUpdates)) roots
  && ordered == map toString previousUpdates
) "Snajpagent Update needs distinct predecessors followed by the retained update chain";
application.overrideAttrs (old: {
  # Native auth revisions require real user xattrs outside the Nix sandbox.
  # Run this check on the host before enabling a new target.
  passthru = old.passthru // {
    # The first two detached CLIs still in service recognize only the
    # declaration and its immediate successor link, respectively.
    inherit roomVerifier;
    # Older detached CLIs only read the original declaration and current
    # symlink. Keep both pinned to the pair they were launched against.
    previousPrimary = if previousPrimary == null then null else
      previousPrimary.legacyPrimary or previousPrimary;
    previousTarget = if previousPrimary == null then null else
      previousPrimary.legacyTarget or (lib.last previousUpdates);
    # The next generation of CLI reads the current declaration and active link.
    priorCLI = if previousPrimary != null && previousPrimary ? priorCLI then previousPrimary.priorCLI
      else if previousPrimary != null && previousPrimary ? legacyPrimary then {
      primary = previousPrimary;
      target = lib.last previousUpdates;
    } else null;
    selectedCLI = if previousPrimary != null && previousPrimary ? priorCLI then {
      primary = previousPrimary;
      target = lib.last previousUpdates;
    } else null;
    retainedUpdateCLI = if previousUpdates == [ ] then null
      else builtins.elemAt previousUpdates (lib.min 1 (builtins.length previousUpdates - 1));
    retainedUpdateLink = if builtins.length previousUpdates >= 3
      then builtins.elemAt previousUpdates 2 else null;
    teamUpdateCheck = writeShellApplication {
      name = "check-snajpagent-team-update";
      runtimeInputs = [ coreutils openssl python3 ];
      text = ''
        tmp=$(mktemp -d)
        trap 'rm -rf -- "$tmp"' EXIT
        cd "$tmp"
        export HOME="$tmp" TMPDIR="$tmp"
        cp -R ${primary.ordinaryNewReplay.writer.src}/tests tests
        chmod -R u+w tests
        ln -s ${primary.ordinaryNewReplay.decoder} tests/test_store
        export PYTHONPATH="$PWD/tests"
        for app in ${primary} ${writer}; do
          python3 ${./tests/snajpagent-image-history.py} "$app/bin/snajpagent" ${reader}/bin/snajpagent
        done
        python3 ${./tests/snajpagent-active-selection.py} ${writer}/bin/snajpagent ${reader}/bin/snajpagent ${roomVerifier}/bin/snajpagent
        python3 ${./tests/snajpagent-compact-size.py} ${writer}/bin/snajpagent
        for source in ${lib.escapeShellArgs roots}; do
          ROOM_VERIFIER="${roomVerifier}/bin/snajpagent" \
          UPGRADE_SOURCE="$source/bin/snajpagent" \
            python3 ${./tests/snajpagent-update-replay.py} \
              ${writer}/bin/snajpagent
        done
      '';
    };
  };
  postFixup = old.postFixup + ''
    share="$out/share/dev-workspace"
    test "$(readlink -f "$out/bin/snajpagent")" = "$(readlink -f "${primary}/bin/snajpagent")"
    ln -sfn ${writer}/bin/snajpagent "$out/bin/snajpagent"
    cmp "$share/portal-serving.json" "${primary}/share/dev-workspace/portal-serving.json"
    cmp "$share/portal-serving-ordinary-predecessors.json" "${primary}/share/dev-workspace/portal-serving-ordinary-predecessors.json"
    rm "$share/portal-serving.json"
    test "$(readlink -f "$share/session-tools/dev-session")" = "$out/bin/dev-session"
    install -m444 ${marker} "$share/snajpagent-update.json"
    ${lib.optionalString (modelProfiles != null) ''
      install -m444 ${offers} "$share/snajpagent-team-models.json"
    ''}
  '';
})
