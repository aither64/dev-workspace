set -eu

jq=$1
declaration=$2
application=$3
primary=$4
previous=$5
qualified_reader=$6
original_reader_sha256=$7

expected=$("$jq" -ce 'del(.primaryPackage, .previousPrimaryPackage) | .useOwnWriter = true' "$declaration")
read_previous() {
  "$jq" -er --argjson expected "$expected" '
    .reader as $reader |
    if ($reader | type == "string" and test("^/nix/store/[a-z0-9]{32}-[^/]+/bin/snajpagent$")) and
       ((has("previousPrimaryPackage") | not) or
        (.previousPrimaryPackage | type == "string" and test("^/nix/store/[a-z0-9]{32}-[^/]+$"))) and
       del(.previousPrimaryPackage) == ($expected | .reader = $reader)
    then .previousPrimaryPackage // ""
    else error("invalid own-writer serving declaration") end
  ' "$1/share/dev-workspace/portal-serving.json"
}

runtime=$("$jq" -er .runtimeRoot "$declaration")
paired=$("$jq" -er .pairedPackage "$declaration")
reader=$("$jq" -er .reader "$declaration")
paired_reader=$("$jq" -er --argjson expected "$expected" '
  .reader as $reader |
  if ($reader | type == "string" and test("^/nix/store/[a-z0-9]{32}-[^/]+/bin/snajpagent$")) and
     . == ($expected | del(.pairedPackage, .useOwnWriter) | .reader = $reader)
  then $reader
  else error("invalid paired serving declaration") end
' "$paired/share/dev-workspace/portal-serving.json")
head=$application
if [[ -n "$primary" ]]; then
  head=$primary
  previous=$(read_previous "$primary")
fi

if [[ -z "$previous" ]]; then
  test -z "$qualified_reader"
  exit
fi

case "$previous" in "$application"|"$head"|"$paired"|"$runtime") exit 1 ;; esac
tail=$(read_previous "$previous")
if [[ -z "$tail" ]]; then
  test -z "$qualified_reader"
else
  case "$tail" in "$application"|"$head"|"$previous"|"$paired"|"$runtime") exit 1 ;; esac
  older=$(read_previous "$tail")
  test -z "$older"
  if [[ -n "$primary" ]]; then
    test -n "$qualified_reader"
    original_reader=$("$jq" -er .reader "$primary/share/dev-workspace/portal-serving.json")
    printf '%s  %s\n' "$original_reader_sha256" "$original_reader" | sha256sum --check
    test ! "$qualified_reader" -ef "$original_reader"
    test ! "$qualified_reader" -ef "$reader"
  fi
  for retained in "$runtime" "$paired" "$previous"; do
    test ! "$tail/bin/snajpagent" -ef "$retained/bin/snajpagent"
  done
  for retained in "$runtime" "$paired"; do
    test ! "$previous/bin/snajpagent" -ef "$retained/bin/snajpagent"
  done
  previous_reader=$("$jq" -er .reader "$previous/share/dev-workspace/portal-serving.json")
  tail_reader=$("$jq" -er .reader "$tail/share/dev-workspace/portal-serving.json")
  for retained_reader in "$paired_reader" "$previous_reader" "$tail_reader"; do
    test "$reader" != "$retained_reader"
    if [[ -n "$primary" ]]; then
      test "$qualified_reader" != "$retained_reader"
    fi
  done
fi

for original in "$runtime" "$paired" "$previous" "$tail"; do
  if [[ -n "$original" ]]; then
    test ! "$head/bin/snajpagent" -ef "$original/bin/snajpagent"
    test ! "$reader" -ef "$original/bin/snajpagent"
    if [[ -n "$qualified_reader" ]]; then
      test ! "$qualified_reader" -ef "$original/bin/snajpagent"
    fi
  fi
done
test ! "$head/bin/snajpagent" -ef "$reader"
if [[ -n "$qualified_reader" ]]; then
  test ! "$head/bin/snajpagent" -ef "$qualified_reader"
  test ! "$head/bin/snajpagent" -ef "$original_reader"
fi
