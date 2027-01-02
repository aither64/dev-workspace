{ snajpagent, system }:
let
  pkgs = import snajpagent.inputs.nixpkgs { inherit system; };
  development = snajpagent.devShells.${system}.default;
  revision = snajpagent.rev;
  # GitHub flake snapshots lack tags. Preserve the pinned source's reachable version base.
  version = "0.99.9-${builtins.substring 0 8 revision}";
in
pkgs.stdenv.mkDerivation ({
  pname = "snajpagent";
  inherit version;
  src = snajpagent;

  nativeBuildInputs = [ pkgs.pkg-config ];
  inherit (development) buildInputs;
  enableParallelBuilding = true;
  strictDeps = true;

  preConfigure = development.shellHook;
  configureFlags = [
    "--with-vm"
    "--require-av"
    "--require-pdf"
    "--require-audio-device"
  ];
  makeFlags = [
    "BUILD_VERSION=${version}"
    "GIT_HEAD=${revision}"
    "UPDATE_BASE_URL="
    # Keep upstream's command-based Office import available with an installed soffice.
    "WITH_OFFICE_COMMANDS=1"
  ];

  postInstall = ''
    cp -R "''${RESIDENT_SPEECH_LIB%/lib/*}/share/snajpagent-speech" "$out/share/snajpagent-speech"
  '';

  doInstallCheck = true;
  installCheckPhase = ''
    runHook preInstallCheck
    actualVersion=$("$out/bin/snajpagent" -V)
    if [ "$actualVersion" != 'snajpagent ${version}' ]; then
      echo "Unexpected snajpagent version: $actualVersion" >&2
      exit 1
    fi
    # Native workspace startup requires a UTF-8 locale, even for help.
    LC_ALL=C.UTF-8 LOCALE_ARCHIVE=${pkgs.glibcLocales}/lib/locale/locale-archive \
      "$out/bin/snajpagent" vm --help
    runHook postInstallCheck
  '';

  passthru.sourceRevision = revision;
  meta = {
    description = "Native snajpagent CLI and terminal workspace";
    homepage = "https://github.com/snajpa/snajpagent";
    license = pkgs.lib.licenses.gpl2Only;
    mainProgram = "snajpagent";
    platforms = pkgs.lib.platforms.linux;
  };
} // pkgs.lib.optionalAttrs (revision == "ad9f7708577e7394db2a16f4f55287a0d11aa9de") {
  # Only the passive reader projects stepped display pages.
  patches = [
    ./patches/snajpagent-display-selection.patch
    ./patches/snajpagent-peer-reader.patch
    ./patches/snajpagent-active-projection.patch
    ./patches/snajpagent-active-reader.patch
    ./patches/snajpagent-display-prefix.patch
    ./patches/snajpagent-display-irc.patch
    ./patches/snajpagent-display-scan.patch
    ./patches/snajpagent-display-decode.patch
    ./patches/snajpagent-display-paging.patch
    ./patches/snajpagent-display-accounting.patch
    ./patches/snajpagent-display-pipeline.patch
    ./patches/snajpagent-peer-timer.patch
    ./patches/snajpagent-display-joined-room.patch
    ./patches/snajpagent-display-frontier.patch
  ];
  buildInputs = development.buildInputs ++ [ pkgs.nettle pkgs.mimalloc ];
  NIX_LDFLAGS = "-lnettle";
  postConfigure = ''
    # Prefer throughput over the upstream size profile in the passive reader.
    echo 'override CFLAGS += -O3 -fopenmp' >> config.mk
    # Prepared JSON is allocated on workers and freed by the reducer.
    echo 'override LDFLAGS += -fopenmp -Wl,--no-as-needed -lmimalloc -Wl,--as-needed' >> config.mk
  '';
  postBuild = ''
    $CC -Isrc -ffunction-sections -finstrument-functions -c src/base.c -o scan-base.o
    $CC -Isrc -Wl,--gc-sections ${./tests/snajpagent-display-scan.c} scan-base.o -o scan-test
    ./scan-test
    make $makeFlags -f Makefile -f - irc-test decode-test frontier-test paging-test <<'MAKE'
    .RECIPEPREFIX := >
    irc-test: $(filter-out src/history_helper.o,$(COMMON_OBJ))
    >$(CC) $(OBJECT_CPPFLAGS) $(JANSSON_CFLAGS) $(CURL_CFLAGS) $(CFLAGS) -UNDEBUG -Isrc $(LDFLAGS) -o $@ ${./tests/snajpagent-display-irc.c} $^ $(LDLIBS) $(CURL_LIBS)
    decode-test: $(filter-out src/store.o,$(COMMON_OBJ))
    >$(CC) $(OBJECT_CPPFLAGS) $(JANSSON_CFLAGS) $(CURL_CFLAGS) $(CFLAGS) -UNDEBUG -Isrc $(LDFLAGS) -Wl,--wrap=json_loadb -o $@ ${./tests/snajpagent-display-decode.c} $^ $(LDLIBS) $(CURL_LIBS)
    frontier-test: $(filter-out src/store.o,$(COMMON_OBJ))
    >$(CC) $(OBJECT_CPPFLAGS) $(JANSSON_CFLAGS) $(CURL_CFLAGS) $(CFLAGS) -UNDEBUG -Isrc $(LDFLAGS) -o $@ ${./tests/snajpagent-display-frontier.c} $^ $(LDLIBS) $(CURL_LIBS)
    paging-test: $(filter-out src/history_helper.o,$(COMMON_OBJ))
    >$(CC) $(OBJECT_CPPFLAGS) $(JANSSON_CFLAGS) $(CURL_CFLAGS) $(CFLAGS) -UNDEBUG -Isrc $(LDFLAGS) -o $@ ${./tests/snajpagent-display-paging.c} $^ $(LDLIBS) $(CURL_LIBS)
    MAKE
    ./irc-test
    ./paging-test
    ./decode-test
    ./frontier-test
  '';
} // pkgs.lib.optionalAttrs (revision == "8ac06ab1b4c867e4dbd4455118727f95ed6c833b") {
  # Replay uses the same bounded UTF-8 scan and SHA-256 implementation as the reader.
  buildInputs = development.buildInputs ++ [ pkgs.nettle ];
  NIX_LDFLAGS = "-lnettle";
  patches = [
    ./patches/snajpagent-team-provider.patch
    ./patches/snajpagent-peer-writer.patch
    ./patches/snajpagent-update-replay.patch
    ./patches/snajpagent-display-scan.patch
    ./patches/snajpagent-image-history.patch
    ./patches/snajpagent-cycle.patch
    ./patches/snajpagent-host-steer.patch
  ];
  postBuild = ''
    if [ -x snajpagent ]; then
      make $makeFlags -f Makefile -f - cycle-test host-steer-test <<'MAKE'
    .RECIPEPREFIX := >
    cycle-test: $(COMMON_OBJ)
    >$(CC) $(OBJECT_CPPFLAGS) $(JANSSON_CFLAGS) $(CURL_CFLAGS) $(CFLAGS) -UNDEBUG -Isrc $(LDFLAGS) -o $@ ${./tests/snajpagent-cycle.c} $(COMMON_OBJ) $(LDLIBS) $(CURL_LIBS)
    host-steer-test: $(COMMON_OBJ)
    >$(CC) $(OBJECT_CPPFLAGS) $(JANSSON_CFLAGS) $(CURL_CFLAGS) $(CFLAGS) -UNDEBUG -Isrc $(LDFLAGS) -Wl,--wrap=snag_app_active_input_pump -Wl,--wrap=snag_app_context_cancelled -o $@ ${./tests/snajpagent-host-steer.c} $(COMMON_OBJ) $(LDLIBS) $(CURL_LIBS)
    MAKE
      ./host-steer-test
      ./cycle-test
    fi
  '';
})
