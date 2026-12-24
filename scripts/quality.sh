#!/usr/bin/env bash

# Keep running after a failed gate so the summary can report every gate.
set -u

gates=(format vet style complexity coverage tests architecture)
selected_gates=()
results=()
notes=()
reports=()
failed_gates=()
golangci_lint_version=v2.13.1
concurrent_result_directory=""
concurrent_gate_pids=()
quality_index=""
caller_git_index="${GIT_INDEX_FILE:-}"
coverage_profile_path=""
shared_test_run=0
test_run_status=0
test_run_output=""
test_run_pid=""
test_run_output_path=""
unset GIT_INDEX_FILE

run_git() {
  local index_file="$quality_index"

  if [[ -z "$index_file" ]]; then
    index_file="$caller_git_index"
  fi
  if [[ -n "$index_file" ]]; then
    GIT_INDEX_FILE="$index_file" command git "$@"
    return $?
  fi
  command git "$@"
}

format() {
  local go_file
  local -a go_files=()

  while IFS= read -r go_file; do
    go_files+=("$go_file")
  done < <(run_git ls-files '*.go')

  if (( ${#go_files[@]} == 0 )); then
    return 0
  fi

  unformatted="$(gofmt -l "${go_files[@]}")"
  if [ -n "$unformatted" ]; then
    echo "The following Go files are not formatted:"
    echo "$unformatted"
    return 1
  fi
}

vet() {
  local failed=0

  shellcheck scripts/*.sh || failed=1
  go vet ./... || failed=1
  go mod tidy || failed=1
  run_git diff --exit-code -- go.mod go.sum || failed=1

  return "$failed"
}

quality_base_ref() {
  local requested_base_ref="${QUALITY_BASE_REF:-}"
  local github_base_ref="${GITHUB_BASE_REF:-}"
  local base_ref
  local -a candidate_refs=()

  if [[ -n "$requested_base_ref" ]]; then
    if run_git rev-parse --verify "${requested_base_ref}^{commit}" >/dev/null 2>&1; then
      printf '%s\n' "$requested_base_ref"
      return 0
    fi
    printf "QUALITY_BASE_REF '%s' does not name an existing commit.\n" "$requested_base_ref" >&2
    return 1
  fi

  if [[ -n "$github_base_ref" ]]; then
    candidate_refs+=("origin/$github_base_ref" "$github_base_ref")
    for base_ref in "${candidate_refs[@]}"; do
      if run_git rev-parse --verify "${base_ref}^{commit}" >/dev/null 2>&1; then
        printf '%s\n' "$base_ref"
        return 0
      fi
    done
    printf "GITHUB_BASE_REF '%s' does not name an existing ref; tried origin/%s and %s.\n" \
      "$github_base_ref" "$github_base_ref" "$github_base_ref" >&2
    return 1
  fi

  candidate_refs+=(origin/main main)

  for base_ref in "${candidate_refs[@]}"; do
    if run_git rev-parse --verify "${base_ref}^{commit}" >/dev/null 2>&1; then
      printf '%s\n' "$base_ref"
      return 0
    fi
  done

  printf '%s\n' "No quality-gate base ref exists; tried origin/main and main." >&2
  return 1
}

quality_merge_base() {
  local base_ref=$1
  local merge_base

  if ! merge_base="$(run_git merge-base "$base_ref" HEAD 2>/dev/null)"; then
    printf "Could not determine the merge base for quality-gate base ref '%s'.\n" "$base_ref" >&2
    return 1
  fi
  if [[ -z "$merge_base" ]]; then
    printf "Could not determine the merge base for quality-gate base ref '%s'.\n" "$base_ref" >&2
    return 1
  fi

  printf '%s\n' "$merge_base"
}

style() {
  local installed_version
  local base_ref
  local merge_base
  local changed_file
  local changed_files
  local changed_file_count=0
  local base_note
  local lint_output
  local lint_status=0
  local -a changed_go_files=()

  if ! base_ref="$(quality_base_ref)"; then
    echo "Could not determine the quality-gate base ref." >&2
    return 1
  fi

  if ! merge_base="$(quality_merge_base "$base_ref")"; then
    return 1
  fi

  if ! changed_files="$(run_git diff --name-only --diff-filter=ACMR "$merge_base" --)"; then
    printf "Could not list files changed from quality-gate merge base '%s'.\n" "$merge_base" >&2
    return 1
  fi

  while IFS= read -r changed_file; do
    if [[ -z "$changed_file" ]]; then
      continue
    fi
    (( changed_file_count += 1 ))
    case "$changed_file" in
      *.go) changed_go_files+=("$changed_file") ;;
    esac
  done <<<"$changed_files"

  base_note=$(printf 'base %s, %d changed files' "$base_ref" "$changed_file_count")

  if (( ${#changed_go_files[@]} == 0 )); then
    printf '%s\n' "$base_note"
    return 0
  fi

  if ! command -v golangci-lint >/dev/null 2>&1; then
    printf '%s\n' "$base_note"
    echo "golangci-lint ${golangci_lint_version} is required for the style gate." >&2
    return 1
  fi

  if ! installed_version="$(golangci-lint version --short)"; then
    printf '%s\n' "$base_note"
    echo "Could not determine the golangci-lint version." >&2
    return 1
  fi
  if [[ "$installed_version" != "${golangci_lint_version#v}" ]]; then
    printf '%s\n' "$base_note"
    echo "golangci-lint ${golangci_lint_version} is required; found ${installed_version}." >&2
    return 1
  fi

  lint_output="$(golangci-lint run --new-from-merge-base="$merge_base" ./... 2>&1)" || lint_status=$?
  if [[ "$lint_output" == *"Can't process results by diff processor"* ]]; then
    printf '%s\n' "FAIL  golangci-lint lost the diff; reported faults may include files this branch does not touch."
    if [[ -n "$lint_output" ]]; then
      printf '%s\n' "$lint_output"
    fi
    printf '%s\n' "$base_note"
    return 1
  fi
  printf '%s\n' "$base_note"
  if (( lint_status != 0 )); then
    if [[ -n "$lint_output" ]]; then
      printf '%s\n' "$lint_output"
    fi
    return "$lint_status"
  fi
  if [[ -n "$lint_output" ]]; then
    printf '%s\n' "$lint_output"
  fi
}

report_file_growth() {
  local merge_base="$1"
  local previous_file="$2"
  local changed_file="$3"
  local file_line_limit="$4"
  local output_variable="$5"
  local current_lines
  local previous_lines=0
  local grew_past_limit

  current_lines="$(awk 'END { print NR + 0 }' "$changed_file")"
  if [[ -n "$previous_file" ]] && run_git cat-file -e "$merge_base:$previous_file" 2>/dev/null; then
    previous_lines="$(run_git show "$merge_base:$previous_file" | awk 'END { print NR + 0 }')"
  fi
  grew_past_limit=$(( current_lines > file_line_limit && current_lines > previous_lines ))
  if (( grew_past_limit )); then
    printf -v "$output_variable" '%s%s grew from %s to %s lines (limit: %s). Move a separate concern out of the file.\n' \
      "${!output_variable}" "$changed_file" "$previous_lines" "$current_lines" "$file_line_limit"
  fi
}

complexity() {
  local complexity_limit=10
  local file_line_limit=700
  local base_ref
  local merge_base
  local changed_file
  local all_changed_files
  local changed_status
  local previous_file
  local changed_file_count=0
  local changed_ranges
  local over_limit_output
  local over_limit_status=0
  local all_functions_output
  local all_functions_status=0
  local violations
  local file_growth_violations=""
  local failed=0
  local -a changed_files=()

  if ! base_ref="$(quality_base_ref)"; then
    echo "Could not determine the quality-gate base ref." >&2
    return 1
  fi

  if ! merge_base="$(quality_merge_base "$base_ref")"; then
    return 1
  fi

  if ! all_changed_files="$(run_git -c core.quotePath=false diff --name-status --find-renames --diff-filter=ACMR "$merge_base" --)"; then
    printf "Could not list files changed from quality-gate merge base '%s'.\n" "$merge_base" >&2
    return 1
  fi

  while IFS=$'\t' read -r changed_status previous_file changed_file; do
    if [[ -z "$changed_status" ]]; then
      continue
    fi
    (( changed_file_count += 1 ))
    # Only renames and copies list two paths.
    changed_file="${changed_file:-$previous_file}"
    if [[ "$changed_status" == C* ]]; then
      previous_file=""
    fi
    case "$changed_file" in
      *_test.go) ;;
      *.go)
        changed_files+=("$changed_file")
        report_file_growth "$merge_base" "$previous_file" "$changed_file" "$file_line_limit" file_growth_violations
        ;;
    esac
  done <<<"$all_changed_files"

  printf 'base %s, %d changed files\n' "$base_ref" "$changed_file_count"

  if (( ${#changed_files[@]} == 0 )); then
    return 0
  fi

  if [[ -n "$file_growth_violations" ]]; then
    printf '%s' "$file_growth_violations"
    failed=1
  fi

  if ! command -v gocyclo >/dev/null 2>&1; then
    echo "gocyclo is required for the complexity gate." >&2
    return 1
  fi

  changed_ranges="$(
    run_git diff --no-ext-diff --unified=0 "$merge_base" -- "${changed_files[@]}" |
      awk '
        /^\+\+\+ b\// {
          file = substr($0, 7)
          next
        }
        /^@@ / {
          range = $0
          sub(/^.*\+/, "", range)
          split(range, parts, " ")
          split(parts[1], bounds, ",")
          start = bounds[1] + 0
          count = bounds[2] == "" ? 1 : bounds[2] + 0
          if (count == 0) {
            count = 1
          }
          printf "%s\t%d\t%d\n", file, start, start + count - 1
        }
      '
  )"

  over_limit_output="$(gocyclo -over "$complexity_limit" "${changed_files[@]}" 2>&1)" || over_limit_status=$?
  if (( over_limit_status > 1 )); then
    printf '%s\n' "$over_limit_output" >&2
    return 1
  fi
  if [[ -z "$over_limit_output" ]]; then
    if (( ! failed )); then
      printf '%s\n' "PASS  changed functions are at or below complexity $complexity_limit"
    fi
    return "$failed"
  fi

  all_functions_output="$(gocyclo "${changed_files[@]}" 2>&1)" || all_functions_status=$?
  if (( all_functions_status != 0 )); then
    printf '%s\n' "$all_functions_output" >&2
    return 1
  fi

  violations="$(
    {
      if [[ -n "$changed_ranges" ]]; then
        while IFS= read -r changed_range; do
          printf 'R\t%s\n' "$changed_range"
        done <<<"$changed_ranges"
      fi
      while IFS= read -r function; do
        printf 'A\t%s\n' "$function"
      done <<<"$all_functions_output"
      while IFS= read -r function; do
        printf 'O\t%s\n' "$function"
      done <<<"$over_limit_output"
    } | awk -F '\t' '
      function location_file(value) {
        sub(/:[0-9]+:[0-9]+$/, "", value)
        return value
      }
      function location_line(value) {
        sub(/:[0-9]+$/, "", value)
        sub(/^.*:/, "", value)
        return value + 0
      }
      function location_from_line(value, fields) {
        split(value, fields, /[[:space:]]+/)
        return fields[length(fields)]
      }
      $1 == "R" {
        range_file = $2
        range_index = ++range_count[range_file]
        range_start[range_file, range_index] = $3 + 0
        range_end[range_file, range_index] = $4 + 0
        next
      }
      $1 == "A" {
        line = substr($0, 3)
        location = location_from_line(line)
        if (location !~ /:[0-9]+:[0-9]+$/) {
          next
        }
        function_index++
        function_file[function_index] = location_file(location)
        function_start[function_index] = location_line(location)
        next
      }
      $1 == "O" {
        line = substr($0, 3)
        location = location_from_line(line)
        if (location !~ /:[0-9]+:[0-9]+$/) {
          next
        }
        file = location_file(location)
        start = location_line(location)
        end = 2147483647
        for (candidate = 1; candidate <= function_index; candidate++) {
          if (function_file[candidate] == file && function_start[candidate] > start && function_start[candidate] < end) {
            end = function_start[candidate] - 1
          }
        }
        for (candidate = 1; candidate <= range_count[file]; candidate++) {
          if (range_start[file, candidate] <= end && range_end[file, candidate] >= start) {
            print line
            break
          }
        }
      }
    '
  )"

  if [[ -z "$violations" ]]; then
    if (( ! failed )); then
      printf '%s\n' "PASS  no changed functions exceed complexity $complexity_limit"
    fi
    return "$failed"
  fi

  printf 'Functions above complexity limit %d:\n' "$complexity_limit"
  printf '%s\n' "$violations"
  return 1
}

create_coverage_profile() {
  coverage_profile_path="$(mktemp "${TMPDIR:-/tmp}/syl-coverage.XXXXXX")"
}

coverage() {
  local coverage_limit=80
  local test_output
  local test_status=0
  local base_ref
  local merge_base
  local all_changed_files
  local changed_file
  local changed_file_count=0
  local changed_go_file_count=0
  local coverage_diff
  local coverage_data
  local changed_go_line_count=0
  local changed_candidate_count=0
  local examined_line_count=0
  local covered_line_count=0
  local data_type
  local data_value
  local data_extra
  local uncovered_lines=""
  local coverage_percentage

  if (( shared_test_run )); then
    test_status=$test_run_status
    test_output=$test_run_output
  else
    if ! create_coverage_profile; then
      echo "Could not create the coverage profile." >&2
      return 1
    fi
    trap 'stop_coverage_test_run 130' INT
    trap 'stop_coverage_test_run 143' TERM
    if ! start_coverage_test_run ./... "-coverprofile=$coverage_profile_path"; then
      echo "Could not start the coverage test run." >&2
      cleanup_coverage_profile
      return 1
    fi
    finish_coverage_test_run
    test_status=$test_run_status
    test_output=$test_run_output
  fi
  if (( test_status != 0 )); then
    printf '%s\n' "Coverage test run failed:" "$test_output"
    cleanup_coverage_profile
    return 1
  fi

  if ! base_ref="$(quality_base_ref)"; then
    echo "Could not determine the quality-gate base ref." >&2
    cleanup_coverage_profile
    return 1
  fi

  if ! merge_base="$(quality_merge_base "$base_ref")"; then
    cleanup_coverage_profile
    return 1
  fi

  if ! all_changed_files="$(run_git diff --name-only --diff-filter=ACMR "$merge_base" --)"; then
    printf "Could not list files changed from quality-gate merge base '%s'.\n" "$merge_base" >&2
    cleanup_coverage_profile
    return 1
  fi

  while IFS= read -r changed_file; do
    if [[ -z "$changed_file" ]]; then
      continue
    fi
    (( changed_file_count += 1 ))
    case "$changed_file" in
      # Test files are never instrumented in the coverage profile, so a change
      # that only touches *_test.go has no coverable lines to examine.
      *_test.go) ;;
      *.go) (( changed_go_file_count += 1 )) ;;
    esac
  done <<<"$all_changed_files"

  coverage_diff=""
  if (( changed_go_file_count > 0 )); then
    if ! coverage_diff="$(run_git diff --no-ext-diff --unified=0 "$merge_base" -- '*.go' ':(exclude)*_test.go')"; then
      printf "Could not collect changed lines from quality-gate merge base '%s'.\n" "$merge_base" >&2
      cleanup_coverage_profile
      return 1
    fi
  fi

  if ! coverage_data="$(
    awk '
      function is_code_line(content) {
        if (content ~ /^[[:space:]]*$/ ||
            content ~ /^[[:space:]]*\/\// ||
            content ~ /^[[:space:]]*\/\*/ ||
            content ~ /^[[:space:]]*\*\// ||
            content ~ /^[[:space:]]*}[[:space:]]*$/) {
          return 0
        }
        return 1
      }

      FILENAME == ARGV[1] {
        if ($0 ~ /^\+\+\+ b\//) {
          file = substr($0, 7)
          next
        }
        if ($0 ~ /^@@ /) {
          range = $0
          sub(/^@@ -[^ ]+ /, "", range)
          sub(/^\+/, "", range)
          sub(/ .*/, "", range)
          split(range, bounds, ",")
          new_line = bounds[1] + 0
          remaining_lines = bounds[2] == "" ? 1 : bounds[2] + 0
          next
        }
        if (remaining_lines == 0) {
          next
        }
        if ($0 ~ /^\+/) {
          changed_line_count++
          content = substr($0, 2)
          if (is_code_line(content)) {
            key = file SUBSEP new_line
            if (!(key in changed)) {
              changed[key] = 1
              changed_file_name[key] = file
              changed_line_number[key] = new_line
              changed_line_order[++changed_candidate_count] = key
              changed_file_names[file] = 1
            }
          }
          new_line++
          remaining_lines--
          next
        }
        if ($0 ~ /^-/) {
          next
        }
        new_line++
        remaining_lines--
        next
      }

      $0 == "mode: set" || NF < 3 {
        next
      }

      {
        location = $1
        if (location !~ /:[0-9]+\.[0-9]+,[0-9]+\.[0-9]+$/) {
          next
        }
        profile_file = location
        sub(/:[0-9]+\.[0-9]+,[0-9]+\.[0-9]+$/, "", profile_file)
        coordinates = location
        sub(/^.*:/, "", coordinates)
        split(coordinates, bounds, /[,.]/)
        start = bounds[1] + 0
        end = bounds[3] + 0
        hits = $3 + 0

        for (candidate_file in changed_file_names) {
          if (profile_file != candidate_file &&
              (length(profile_file) <= length(candidate_file) ||
               substr(profile_file, length(profile_file) - length(candidate_file) + 1) != candidate_file ||
               substr(profile_file, length(profile_file) - length(candidate_file), 1) != "/")) {
            continue
          }
          for (line = start; line <= end; line++) {
            key = candidate_file SUBSEP line
            if (!(key in changed)) {
              continue
            }
            examined[key] = 1
            if (hits > 0) {
              covered[key] = 1
            }
          }
        }
      }

      END {
        printf "changed\t%d\n", changed_line_count
        printf "candidates\t%d\n", changed_candidate_count
        examined_count = 0
        covered_count = 0
        for (order = 1; order <= changed_candidate_count; order++) {
          key = changed_line_order[order]
          if (!(key in examined)) {
            continue
          }
          examined_count++
          if (key in covered) {
            covered_count++
            continue
          }
          printf "uncovered\t%s\t%d\n", changed_file_name[key], changed_line_number[key]
        }
        printf "examined\t%d\n", examined_count
        printf "covered\t%d\n", covered_count
      }
    ' <(printf '%s\n' "$coverage_diff") "$coverage_profile_path"
  )"; then
    echo "Could not read the coverage profile." >&2
    cleanup_coverage_profile
    return 1
  fi
  while IFS=$'\t' read -r data_type data_value data_extra; do
    case "$data_type" in
      changed) changed_go_line_count=$data_value ;;
      candidates) changed_candidate_count=$data_value ;;
      examined) examined_line_count=$data_value ;;
      covered) covered_line_count=$data_value ;;
      uncovered)
        if [[ -n "$uncovered_lines" ]]; then
          uncovered_lines+=$'\n'
        fi
        uncovered_lines+="$data_value:$data_extra"
        ;;
    esac
  done <<<"$coverage_data"

  printf 'base %s, %d changed files, Changed lines examined: %d\n' \
    "$base_ref" "$changed_file_count" "$examined_line_count"

  if (( changed_go_file_count > 0 && changed_go_line_count == 0 )); then
    printf '%s\n' "FAIL  changed Go files produced no changed lines for coverage; examined 0 lines."
    cleanup_coverage_profile
    return 1
  fi

  if (( changed_candidate_count > 0 && examined_line_count == 0 )); then
    printf '%s\n' "FAIL  changed code lines produced no coverage profile entries; examined 0 lines."
    cleanup_coverage_profile
    return 1
  fi

  if (( examined_line_count == 0 )); then
    printf '%s\n' "PASS  no changed code lines"
    cleanup_coverage_profile
    return 0
  fi

  coverage_percentage=$(( covered_line_count * 10000 / examined_line_count ))
  printf 'Coverage of changed lines: %d.%02d%% (%d/%d), required %d%%.\n' \
    "$(( coverage_percentage / 100 ))" "$(( coverage_percentage % 100 ))" \
    "$covered_line_count" "$examined_line_count" "$coverage_limit"

  if (( covered_line_count * 100 < coverage_limit * examined_line_count )); then
    if [[ -n "$uncovered_lines" ]]; then
      printf '%s\n' "Lines without tests:"
      printf '%s\n' "$uncovered_lines"
    fi
    cleanup_coverage_profile
    return 1
  fi

  printf 'PASS  changed-line coverage meets %d%%\n' "$coverage_limit"
  cleanup_coverage_profile
}

tests() {
  local failed=0

  if (( shared_test_run )); then
    if (( test_run_status != 0 )); then
      printf '%s\n' "Shared test run failed:" "$test_run_output"
      failed=1
    fi
  else
    env -u GIT_INDEX_FILE go test -p=4 -race ./... || failed=1
  fi
  scripts/install_test.sh || failed=1

  return "$failed"
}

architecture() {
  local installed_version

  if ! command -v golangci-lint >/dev/null 2>&1; then
    echo "golangci-lint ${golangci_lint_version} is required for the architecture gate." >&2
    return 1
  fi

  if ! installed_version="$(golangci-lint version --short)"; then
    echo "Could not determine the golangci-lint version." >&2
    return 1
  fi
  if [[ "$installed_version" != "${golangci_lint_version#v}" ]]; then
    echo "golangci-lint ${golangci_lint_version} is required; found ${installed_version}." >&2
    return 1
  fi

  golangci-lint run --enable-only=depguard --tests=false ./...
}

is_known_gate() {
  local requested=$1
  local gate

  for gate in "${gates[@]}"; do
    if [[ "$gate" == "$requested" ]]; then
      return 0
    fi
  done
  return 1
}

show_known_gates() {
  printf 'Known gates:\n'
  printf '  %s\n' "${gates[@]}"
}

first_line() {
  local value=$1

  printf '%s\n' "${value%%$'\n'*}"
}

remove_status_prefix() {
  local value=$1

  case "$value" in
    SKIP*) value=${value#SKIP} ;;
    PASS*) value=${value#PASS} ;;
  esac
  value=${value# }
  value=${value# }
  printf '%s\n' "$value"
}

run_gate() {
  local gate=$1
  local result_index=${2:-}
  local report
  local exit_code
  local result
  local note

  if case "$gate" in
    format) report=$(format 2>&1) ;;
    vet) report=$(vet 2>&1) ;;
    style) report=$(style 2>&1) ;;
    complexity) report=$(complexity 2>&1) ;;
    coverage) report=$(coverage 2>&1) ;;
    tests) report=$(tests 2>&1) ;;
    architecture) report=$(architecture 2>&1) ;;
  esac
  then
    exit_code=0
  else
    exit_code=1
  fi
  if (( exit_code != 0 )); then
    result=FAIL
    note=$(first_line "$report")
    if [[ -z "$note" ]]; then
      note="command failed"
    fi
  else
    report=$(first_line "$report")
    result=PASS
    note=""
    case "$report" in
      SKIP*)
        result=SKIP
        note=$(remove_status_prefix "$report")
        ;;
      PASS*)
        note=$(remove_status_prefix "$report")
        ;;
      base\ *)
        note="$report"
        ;;
    esac
  fi

  if [[ -n "$result_index" ]]; then
    if ! printf '%s\n' "$result" >"$concurrent_result_directory/$result_index.result"; then
      return 1
    fi
    if ! printf '%s\n' "$note" >"$concurrent_result_directory/$result_index.note"; then
      return 1
    fi
    if ! printf '%s' "$report" >"$concurrent_result_directory/$result_index.report"; then
      return 1
    fi
  else
    results+=("$result")
    notes+=("$note")
    reports+=("$report")
    if [[ "$result" == FAIL ]]; then
      failed_gates+=("$gate")
    fi
  fi
  return 0
}

selected_gate_index() {
  local requested_gate=$1
  local index

  for (( index = 0; index < ${#selected_gates[@]}; index++ )); do
    if [[ "${selected_gates[$index]}" == "$requested_gate" ]]; then
      printf '%s\n' "$index"
      return 0
    fi
  done
  return 1
}

run_concurrent_gates() {
  local gate
  local index
  local pid
  local start_file
  local result_directory=$concurrent_result_directory
  local wait_failed=0
  local restore_job_control=0
  local worker_index=0
  local -a pids=()

  case "$-" in
    *m*) restore_job_control=1 ;;
  esac
  set -m

  for gate in "$@"; do
    if ! index="$(selected_gate_index "$gate")"; then
      continue
    fi
    start_file="$result_directory/start.$index"
    (
      trap - EXIT INT TERM
      while [[ ! -e "$start_file" ]]; do
        if [[ ! -d "$result_directory" ]]; then
          exit 1
        fi
        sleep 0.01
      done
      run_gate "$gate" "$index"
    ) </dev/null &
    pid=$!
    pids+=("$pid")
    concurrent_gate_pids+=("$pid")
    : >"$start_file"
  done

  if (( restore_job_control == 0 )); then
    set +m
  fi

  for pid in "${pids[@]}"; do
    if ! wait "$pid"; then
      wait_failed=1
    fi
    concurrent_gate_pids[worker_index]=""
    (( worker_index += 1 ))
  done
  concurrent_gate_pids=()

  return "$wait_failed"
}

load_concurrent_results() {
  local index
  local gate
  local result_file
  local note_file
  local report_file

  for (( index = 0; index < ${#selected_gates[@]}; index++ )); do
    gate=${selected_gates[$index]}
    result_file="$concurrent_result_directory/$index.result"
    note_file="$concurrent_result_directory/$index.note"
    report_file="$concurrent_result_directory/$index.report"
    if [[ ! -r "$result_file" || ! -r "$note_file" || ! -r "$report_file" ]]; then
      results[index]=FAIL
      notes[index]="could not collect the gate result"
      reports[index]=""
    else
      results[index]="$(<"$result_file")"
      notes[index]="$(<"$note_file")"
      reports[index]="$(<"$report_file")"
    fi
    if [[ "${results[$index]}" == FAIL ]]; then
      failed_gates+=("$gate")
    fi
  done
}

# shellcheck disable=SC2329
cleanup_concurrent_gates() {
  local pid

  trap - EXIT INT TERM
  for pid in "${concurrent_gate_pids[@]-}"; do
    if [[ -z "$pid" ]]; then
      continue
    fi
    if ! kill -TERM -- "-$pid" 2>/dev/null; then
      kill -TERM "$pid" 2>/dev/null || true
    fi
  done
  # Give workers time to handle TERM before force-killing their process groups.
  sleep 1
  for pid in "${concurrent_gate_pids[@]-}"; do
    if [[ -z "$pid" ]]; then
      continue
    fi
    kill -KILL -- "-$pid" 2>/dev/null || true
  done
  for pid in "${concurrent_gate_pids[@]-}"; do
    if [[ -n "$pid" ]]; then
      wait "$pid" 2>/dev/null || true
    fi
  done
  concurrent_gate_pids=()

  if [[ -n "$concurrent_result_directory" ]]; then
    rm -rf -- "$concurrent_result_directory"
    concurrent_result_directory=""
  fi
}

run_all_gates_concurrently() {
  if ! concurrent_result_directory="$(mktemp -d "${TMPDIR:-/tmp}/syl-quality.XXXXXX")"; then
    printf '%s\n' "Could not create the Gate result directory; running Gates sequentially." >&2
    for gate in "${selected_gates[@]}"; do
      run_gate "$gate"
    done
    return 0
  fi

  # vet rewrites go.mod and go.sum, so it only overlaps Gates that do not read them.
  run_concurrent_gates format vet complexity || true
  # style can run while the shared test suite is producing its profile.
  if start_shared_test_coverage; then
    run_concurrent_gates style || true
    finish_coverage_test_run
  else
    run_concurrent_gates style || true
  fi
  # tests and coverage consume one race-enabled profile when it is available.
  if (( shared_test_run )); then
    # Both gates read the finished profile, so they can run together.
    run_concurrent_gates tests coverage architecture || true
  else
    run_concurrent_gates tests || true
    run_concurrent_gates coverage architecture || true
  fi
  load_concurrent_results
  if [[ -n "$concurrent_result_directory" ]]; then
    rm -rf -- "$concurrent_result_directory"
    concurrent_result_directory=""
  fi
}

# Gates read changes through git diff and git ls-files, which ignore untracked files.
# Mark them intent-to-add in a private copy of the index so new files are gated
# without touching the index the user stages from.
include_untracked_files() {
  local git_index
  local untracked_files

  if ! untracked_files="$(run_git ls-files --others --exclude-standard)"; then
    printf '%s\n' "Could not list untracked files; Gates will not examine them." >&2
    return 0
  fi
  if [[ -z "$untracked_files" ]]; then
    return 0
  fi

  if ! git_index="$(run_git rev-parse --git-path index)" ||
    ! quality_index="$(mktemp "${TMPDIR:-/tmp}/syl-quality-index.XXXXXX")"; then
    printf '%s\n' "Could not prepare a private index; Gates will not examine untracked files." >&2
    quality_index=""
    return 0
  fi
  if [[ -f "$git_index" ]] && ! cp "$git_index" "$quality_index"; then
    printf '%s\n' "Could not copy the index; Gates will not examine untracked files." >&2
    rm -f -- "$quality_index"
    quality_index=""
    return 0
  fi

  if ! run_git ls-files -z --others --exclude-standard |
    GIT_INDEX_FILE="$quality_index" xargs -0 git add --intent-to-add --; then
    printf '%s\n' "Could not mark untracked files; Gates will not examine them." >&2
    rm -f -- "$quality_index"
    quality_index=""
  fi
  return 0
}

# shellcheck disable=SC2329
cleanup_quality_run() {
  cleanup_concurrent_gates
  cleanup_test_run
  if [[ -n "$coverage_profile_path" ]]; then
    rm -f -- "$coverage_profile_path"
    coverage_profile_path=""
  fi
  if [[ -n "$quality_index" ]]; then
    rm -f -- "$quality_index"
    quality_index=""
  fi
}

# shellcheck disable=SC2329
cleanup_test_run() {
  if [[ -n "$test_run_pid" ]]; then
    kill -TERM -- "-$test_run_pid" 2>/dev/null || kill -TERM "$test_run_pid" 2>/dev/null || true
    wait "$test_run_pid" 2>/dev/null || true
    test_run_pid=""
  fi
  if [[ -n "$test_run_output_path" ]]; then
    rm -f -- "$test_run_output_path"
    test_run_output_path=""
  fi
}

cleanup_coverage_profile() {
  if (( ! shared_test_run )); then
    rm -f -- "$coverage_profile_path"
    coverage_profile_path=""
  fi
}

# shellcheck disable=SC2329
stop_coverage_test_run() {
  local exit_status=$1

  cleanup_test_run
  cleanup_coverage_profile
  exit "$exit_status"
}

# shellcheck disable=SC2329
stop_quality_run() {
  local exit_status=$1

  cleanup_quality_run
  exit "$exit_status"
}

start_coverage_test_run() {
  if ! test_run_output_path="$(mktemp "${TMPDIR:-/tmp}/syl-test-output.XXXXXX")"; then
    return 1
  fi
  set -m
  # Uncapped package parallelism starves the tests that wait on child processes.
  env -u GIT_INDEX_FILE go test -p=4 "$@" >"$test_run_output_path" 2>&1 &
  test_run_pid=$!
  set +m
  return 0
}

finish_coverage_test_run() {
  if wait "$test_run_pid"; then
    test_run_status=0
  else
    test_run_status=$?
  fi
  test_run_pid=""
  test_run_output="$(<"$test_run_output_path")"
  rm -f -- "$test_run_output_path"
  test_run_output_path=""
  return 0
}

start_shared_test_coverage() {
  if ! create_coverage_profile; then
    printf '%s\n' "Could not create the coverage profile; running tests separately from coverage." >&2
    return 1
  fi

  shared_test_run=1
  if ! start_coverage_test_run -race -covermode=atomic "-coverprofile=$coverage_profile_path" ./...; then
    shared_test_run=0
    cleanup_coverage_profile
    printf '%s\n' "Could not start the shared test run; running tests separately from coverage." >&2
    return 1
  fi
}

trap cleanup_quality_run EXIT
trap 'stop_quality_run 130' INT
trap 'stop_quality_run 143' TERM

build_summary() {
  local summary="QUALITY GATE"
  local index
  local gate
  local result
  local note
  local report
  local detail
  local line

  for (( index = 0; index < ${#selected_gates[@]}; index++ )); do
    gate=${selected_gates[$index]}
    result=${results[$index]}
    note=${notes[$index]}
    report=${reports[$index]}
    line=$(printf '  %-14s%s' "$gate" "$result")
    if [[ -n "$note" ]]; then
      line+="   $note"
    fi
    summary+=$'\n'"$line"
    if [[ "$result" == FAIL && -n "$report" ]]; then
      detail=${report#"$note"}
      detail=${detail#$'\n'}
      if [[ -n "$detail" ]]; then
        summary+=$'\n'"$detail"
      fi
    fi
  done

  if (( ${#failed_gates[@]} > 0 )); then
    summary+=$'\n\nFAILED:'
    for gate in "${failed_gates[@]}"; do
      summary+=" $gate"
    done
  fi
  printf '%s\n' "$summary"
}

if (( $# > 1 )); then
  printf 'Usage: %s [gate|--list]\n' "$0"
  show_known_gates
  exit 2
fi

if (( $# == 0 )); then
  selected_gates=("${gates[@]}")
elif [[ "$1" == "--list" ]]; then
  if (( $# != 1 )); then
    printf 'Usage: %s [gate|--list]\n' "$0"
    show_known_gates
    exit 2
  fi
  printf '%s\n' "${gates[@]}"
  exit 0
else
  if ! is_known_gate "$1"; then
    printf 'Unknown gate: %s\n' "$1"
    show_known_gates
    exit 2
  fi
  selected_gates=("$1")
fi

include_untracked_files

if (( $# == 0 )); then
  run_all_gates_concurrently
else
  for gate in "${selected_gates[@]}"; do
    run_gate "$gate"
  done
fi

summary=$(build_summary)
printf '%s\n' "$summary"

if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  if ! printf '%s\n' "$summary" >>"$GITHUB_STEP_SUMMARY"; then
    printf 'Could not write GitHub step summary: %s\n' "$GITHUB_STEP_SUMMARY" >&2
  fi
fi

if (( ${#failed_gates[@]} > 0 )); then
  exit 1
fi

exit 0
