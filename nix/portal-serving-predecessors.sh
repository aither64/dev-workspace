set -eu

jq=$1
declaration=$2
application=$3
primary=$4
previous=$5
qualified_reader=$6
original_reader_sha256=$7
shift 7

expected=$("$jq" -ce 'del(.primaryPackage, .previousPrimaryPackage, .recoveryPackage, .updatePackage, .updateHost) | .useOwnWriter = true' "$declaration")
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

# The measured R proof selects the fixed R chain. Ordinary New adds one
# exact saved R predecessor with its own separate measured proof.
if [[ $# -ne 0 ]]; then
  [[ $# -eq 8 || $# -eq 13 || $# -eq 14 ]]
  rebased_writer_sha256=$1
  rebased_reader_sha256=$2
  n_writer_sha256=$3
  h_writer_sha256=$4
  d_writer_sha256=$5
  b_writer_sha256=$6
  saved_n_reader=$7
  saved_n_reader_sha256=$8

  rebased_app=$head
  saved_r_reader=""
  ordinary_apps=()
  if [[ $# -ge 13 ]]; then
    ordinary_reader=$reader
    if [[ -n "$primary" ]]; then
      ordinary_reader=$("$jq" -er .reader "$head/share/dev-workspace/portal-serving.json")
    fi
    if [[ $# -eq 14 ]]; then
      ordinary_pins=$("$jq" -er '
        if type == "array" and length > 0 and all(.[];
          type == "object" and keys == ["app", "boundFailedDirect", "writerSHA256"] and
          (.app | type == "string" and test("^/nix/store/[a-z0-9]{32}-[^/]+$")) and
          (.writerSHA256 | type == "string" and test("^[a-f0-9]{64}$")) and
          (.boundFailedDirect | type == "boolean")
        ) then .[] | [.app, .writerSHA256] | @tsv
        else error("invalid ordinary predecessor list") end
      ' "${14}")
      while IFS=$'\t' read -r app writer_sha256; do
        test -n "$app" && test "$app" = "$previous"
        for used in "$application" "$head" "$paired" "$runtime" "${ordinary_apps[@]}"; do
          test "$app" != "$used"
        done
        previous=$(read_previous "$app")
        test "$("$jq" -er .reader "$app/share/dev-workspace/portal-serving.json")" = "$ordinary_reader"
        printf '%s  %s\n' "$writer_sha256" "$app/bin/snajpagent" | sha256sum --check
        ordinary_apps+=("$app")
      done <<< "$ordinary_pins"
    fi
    rebased_app=$previous
    test -n "$rebased_app"
    test "$rebased_app" = "$9"
    case "$rebased_app" in "$application"|"$head"|"$paired"|"$runtime") exit 1 ;; esac
    previous=$(read_previous "$rebased_app")
    saved_r_reader=${12}
    if [[ -n "$primary" ]]; then
      test -n "$saved_r_reader"
      printf '%s  %s\n' "${13}" "$saved_r_reader" | sha256sum --check
    else
      test -z "$saved_r_reader"
    fi
    printf '%s  %s\n' "${10}" "$head/bin/snajpagent" "${11}" "$ordinary_reader" | sha256sum --check
  fi

  test -n "$previous"
  case "$previous" in "$application"|"$head"|"$paired"|"$runtime"|"$rebased_app") exit 1 ;; esac
  h=$(read_previous "$previous")
  test -n "$h"
  case "$h" in "$application"|"$head"|"$paired"|"$runtime"|"$previous"|"$rebased_app") exit 1 ;; esac
  d=$(read_previous "$h")
  test -n "$d"
  case "$d" in "$application"|"$head"|"$paired"|"$runtime"|"$previous"|"$h"|"$rebased_app") exit 1 ;; esac
  older=$(read_previous "$d")
  test -z "$older"
  for app in "${ordinary_apps[@]}"; do
    case "$app" in "$rebased_app"|"$previous"|"$h"|"$d") exit 1 ;; esac
  done

  rebased_reader=$reader
  if [[ "$rebased_app" != "$application" ]]; then
    rebased_reader=$("$jq" -er .reader "$rebased_app/share/dev-workspace/portal-serving.json")
  fi
  if [[ -n "$primary" ]]; then
    case "$application" in "$head"|"$paired"|"$runtime") exit 1 ;; esac
    test -n "$qualified_reader" && test -n "$saved_n_reader"
    printf '%s  %s\n' "$saved_n_reader_sha256" "$saved_n_reader" | sha256sum --check
  else
    test -z "$qualified_reader" && test -z "$saved_n_reader"
  fi
  n_reader=$("$jq" -er .reader "$previous/share/dev-workspace/portal-serving.json")
  h_reader=$("$jq" -er .reader "$h/share/dev-workspace/portal-serving.json")
  d_reader=$("$jq" -er .reader "$d/share/dev-workspace/portal-serving.json")
  printf '%s  %s\n' \
    "$rebased_writer_sha256" "$rebased_app/bin/snajpagent" \
    "$rebased_reader_sha256" "$rebased_reader" \
    "$n_writer_sha256" "$previous/bin/snajpagent" \
    "$original_reader_sha256" "$n_reader" \
    "$h_writer_sha256" "$h/bin/snajpagent" \
    "$d_writer_sha256" "$d/bin/snajpagent" \
    "$b_writer_sha256" "$paired/bin/snajpagent" | sha256sum --check

  readers=("$rebased_reader" "$n_reader")
  writers=("$head" "$previous" "$h" "$d" "$paired")
  if [[ $# -ge 13 ]]; then
    readers+=("$ordinary_reader")
    writers+=("$rebased_app" "${ordinary_apps[@]}")
    if [[ -n "$saved_r_reader" ]]; then readers+=("$saved_r_reader"); fi
  fi
  if [[ -n "$primary" ]]; then readers+=("$reader" "$qualified_reader" "$saved_n_reader"); fi
  seen_readers=("$paired_reader" "$h_reader" "$d_reader")
  for selected_reader in "${readers[@]}"; do
    for retained_reader in "${seen_readers[@]}"; do
      test "$selected_reader" != "$retained_reader"
      test ! "$selected_reader" -ef "$retained_reader"
    done
    for original in "$application" "$runtime" "${writers[@]}"; do
      test "$selected_reader" != "$original/bin/snajpagent"
      test ! "$selected_reader" -ef "$original/bin/snajpagent"
    done
    seen_readers+=("$selected_reader")
  done
  seen_writers=("$runtime")
  for original in "${writers[@]}"; do
    for retained_writer in "${seen_writers[@]}"; do
      # A supervisor-only release can share the verified native binary
      # with the immediately preceding primary. Both hashes were checked above.
      if [[ ( ( "$original" == "${ordinary_apps[0]:-}" && "$retained_writer" == "$head" ) ||
              ( "$original" == "${ordinary_apps[1]:-}" && "$retained_writer" == "${ordinary_apps[0]:-}" ) ) &&
            "$(readlink -f "$original/bin/snajpagent")" == "$(readlink -f "$retained_writer/bin/snajpagent")" ]]; then
        continue
      fi
      test ! "$original/bin/snajpagent" -ef "$retained_writer/bin/snajpagent"
    done
    if [[ ${#ordinary_apps[@]} -ne 0 ]]; then seen_writers+=("$original"); fi
  done

  recovery=$("$jq" -er '.recoveryPackage // ""' "$declaration")
  if [[ $# -eq 14 ]]; then test -z "$recovery"; fi
  if [[ $# -eq 13 && -n "$recovery" ]]; then
    test -n "$primary"
    recovery_reader=$("$jq" -er --arg h "$h" --arg d "$d" '
      select(keys == ["reader","schema","sources"] and .schema == 2 and .sources == [$h,$d]) |
      .reader | select(type == "string" and test("^/nix/store/[a-z0-9]{32}-[^/]+/bin/snajpagent$"))
    ' "$recovery/share/dev-workspace/snajpagent-recovery-pair.json")
    test ! "$recovery_reader" -ef "$recovery/bin/snajpagent"
    for selected_reader in "${seen_readers[@]}"; do
      test "$selected_reader" != "$recovery_reader"
      test ! "$selected_reader" -ef "$recovery_reader"
      test ! "$selected_reader" -ef "$recovery/bin/snajpagent"
    done
    for original in "$application" "$runtime" "${writers[@]}"; do
      test "$recovery" != "$original"
      test ! "$recovery/bin/snajpagent" -ef "$original/bin/snajpagent"
      test ! "$recovery_reader" -ef "$original/bin/snajpagent"
    done
  fi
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
