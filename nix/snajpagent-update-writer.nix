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
  ];
})
