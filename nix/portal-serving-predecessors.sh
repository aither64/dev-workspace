set -eu

jq=$1
declaration=$2
application=$3
primary=$4
previous=$5
qualified_reader=$6
original_reader_sha256=$7
shift 7

expected=$("$jq" -ce 'del(.primaryPackage, .previousPrimaryPackage, .recoveryPackage, .updateHost) | .useOwnWriter = true' "$declaration")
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

# R adds one exact own-writer predecessor to the N chain. The presence of
# its measured proof arguments selects this check and requires every role.
if [[ $# -ne 0 ]]; then
  test "$#" -eq 8
  rebased_writer_sha256=$1
  rebased_reader_sha256=$2
  n_writer_sha256=$3
  h_writer_sha256=$4
  d_writer_sha256=$5
  b_writer_sha256=$6
  saved_n_reader=$7
  saved_n_reader_sha256=$8

  test -n "$previous"
  case "$previous" in "$application"|"$head"|"$paired"|"$runtime") exit 1 ;; esac
  h=$(read_previous "$previous")
  test -n "$h"
  case "$h" in "$application"|"$head"|"$paired"|"$runtime"|"$previous") exit 1 ;; esac
  d=$(read_previous "$h")
  test -n "$d"
  case "$d" in "$application"|"$head"|"$paired"|"$runtime"|"$previous"|"$h") exit 1 ;; esac
  older=$(read_previous "$d")
  test -z "$older"

  rebased_reader=$reader
  if [[ -n "$primary" ]]; then
    case "$application" in "$head"|"$paired"|"$runtime") exit 1 ;; esac
    test -n "$qualified_reader" && test -n "$saved_n_reader"
    rebased_reader=$("$jq" -er .reader "$head/share/dev-workspace/portal-serving.json")
    printf '%s  %s\n' "$saved_n_reader_sha256" "$saved_n_reader" | sha256sum --check
  else
    test -z "$qualified_reader" && test -z "$saved_n_reader"
  fi
  n_reader=$("$jq" -er .reader "$previous/share/dev-workspace/portal-serving.json")
  h_reader=$("$jq" -er .reader "$h/share/dev-workspace/portal-serving.json")
  d_reader=$("$jq" -er .reader "$d/share/dev-workspace/portal-serving.json")
  printf '%s  %s\n' \
    "$rebased_writer_sha256" "$head/bin/snajpagent" \
    "$rebased_reader_sha256" "$rebased_reader" \
    "$n_writer_sha256" "$previous/bin/snajpagent" \
    "$original_reader_sha256" "$n_reader" \
    "$h_writer_sha256" "$h/bin/snajpagent" \
    "$d_writer_sha256" "$d/bin/snajpagent" \
    "$b_writer_sha256" "$paired/bin/snajpagent" | sha256sum --check

  readers=("$rebased_reader" "$n_reader")
  if [[ -n "$primary" ]]; then readers+=("$reader" "$qualified_reader" "$saved_n_reader"); fi
  seen_readers=("$paired_reader" "$h_reader" "$d_reader")
  for selected_reader in "${readers[@]}"; do
    for retained_reader in "${seen_readers[@]}"; do
      test "$selected_reader" != "$retained_reader"
      test ! "$selected_reader" -ef "$retained_reader"
    done
    for original in "$application" "$head" "$previous" "$h" "$d" "$paired" "$runtime"; do
      test "$selected_reader" != "$original/bin/snajpagent"
      test ! "$selected_reader" -ef "$original/bin/snajpagent"
    done
    seen_readers+=("$selected_reader")
  done
  for original in "$head" "$previous" "$h" "$d" "$paired"; do
    test ! "$original/bin/snajpagent" -ef "$runtime/bin/snajpagent"
  done
  exit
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
