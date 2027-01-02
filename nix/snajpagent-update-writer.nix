# The existing primary is immutable. Only detached updates use this replay
# repair and the bounded managed transport diagnostics.
{ writer }:
writer.overrideAttrs (old: {
  patches = old.patches ++ [
    ./patches/snajpagent-update-initial-gap.patch
    ./patches/snajpagent-active-projection.patch
    ./patches/snajpagent-active-writer.patch
    ./patches/snajpagent-compact-size.patch
    ./patches/snajpagent-provider-failure.patch
    ./patches/snajpagent-update-scan.patch
    ./patches/snajpagent-display-decode.patch
    ./patches/snajpagent-display-pipeline.patch
    ./patches/snajpagent-update-decode.patch
  ];
  postConfigure = (old.postConfigure or "") + ''
    echo 'override CFLAGS += -O3 -fopenmp' >> config.mk
    echo 'override LDFLAGS += -fopenmp' >> config.mk
  '';
  postBuild = (old.postBuild or "") + ''
    $CC -DSNAJPAGENT_VM=1 -UNDEBUG -Isrc -ffunction-sections -Wl,--gc-sections \
      ${./tests/snajpagent-update-scan.c} -o update-scan-test
    ./update-scan-test
    make $makeFlags -f Makefile -f - decode-test <<'MAKE'
    .RECIPEPREFIX := >
    decode-test: $(filter-out src/store.o,$(COMMON_OBJ))
    >$(CC) $(OBJECT_CPPFLAGS) $(JANSSON_CFLAGS) $(CURL_CFLAGS) $(CFLAGS) -UNDEBUG -Isrc $(LDFLAGS) -Wl,--wrap=json_loadb -o $@ ${./tests/snajpagent-display-decode.c} $^ $(LDLIBS) $(CURL_LIBS)
    MAKE
    ./decode-test
  '';
})
