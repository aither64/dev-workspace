# A passive companion to the qualified writer. This executable never owns
# sessions. Retain the existing Room close operation for stopped recovery.
{ writer }:
writer.overrideAttrs (old: {
  pname = "snajpagent-room-verifier";
  patches = old.patches ++ [ ./patches/snajpagent-room-relay.patch ./patches/snajpagent-update-login.patch ];
  postInstall = (old.postInstall or "") + ''
    touch "$out/bin/snajpagent.relay-after"
  '';
  postBuild = (old.postBuild or "") + ''
    $CC -UNDEBUG -Isrc -ffunction-sections -Wl,--gc-sections \
      ${./tests/snajpagent-room-relay.c} src/base.c src/json.c src/store_binary.c \
      -ljansson -lnettle -o relay-test
    ./relay-test
    $CC -UNDEBUG -Isrc -ffunction-sections -Wl,--gc-sections \
      ${./tests/snajpagent-provider-failure.c} src/base.c src/json.c \
      -ljansson -lnettle -o failure-test
    ./failure-test
  '';
})
