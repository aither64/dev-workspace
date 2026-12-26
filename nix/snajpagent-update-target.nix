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
}:
let
  roots = map toString sources;
  predecessors = map (pin: toString pin.package) primary.ordinaryNewPredecessors;
  marker = writeText "snajpagent-update.json" (builtins.toJSON {
    schema = 3;
    primary = toString primary;
    reader = "${reader}/bin/snajpagent";
    sources = roots;
  });
in
assert lib.assertMsg (
  roots != [ ] && lib.unique roots == roots
  && lib.all (root: builtins.elem root predecessors) roots
) "Snajpagent Update needs distinct ordinary predecessors";
application.overrideAttrs (old: {
  # Native auth revisions require real user xattrs outside the Nix sandbox.
  # Run this check on the host before enabling a new target.
  passthru = old.passthru // {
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
        for source in ${lib.escapeShellArgs roots}; do
          UPGRADE_SOURCE="$source/bin/snajpagent" \
            python3 ${./tests/snajpagent-update-replay.py} \
              ${primary.ordinaryNewReplay.writer}/bin/snajpagent
        done
      '';
    };
  };
  postFixup = old.postFixup + ''
    share="$out/share/dev-workspace"
    test "$(readlink -f "$out/bin/snajpagent")" = "$(readlink -f "${primary}/bin/snajpagent")"
    cmp "$share/portal-serving.json" "${primary}/share/dev-workspace/portal-serving.json"
    cmp "$share/portal-serving-ordinary-predecessors.json" "${primary}/share/dev-workspace/portal-serving-ordinary-predecessors.json"
    rm "$share/portal-serving.json"
    test "$(readlink -f "$share/session-tools/dev-session")" = "$out/bin/dev-session"
    install -m444 ${marker} "$share/snajpagent-update.json"
  '';
})
