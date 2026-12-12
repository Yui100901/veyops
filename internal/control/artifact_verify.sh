# Read-only v1 artifact receipts for SSH hosts. Only the digest and byte count
# cross the transport. Exit 44 means absent, 45 means identity changed.
export LC_ALL=C
checksum() {
  local result
  result=$(sha256sum < "$1") || return 1
  printf '%s' "$(cut -d' ' -f1 <<< "$result")"
}
validate_workspace_link() {
  local root="$1" path="$2" rest="$3" cursor part
  [[ "$rest" != /* ]] || return 45
  cursor="$root/${path%/*}"
  while true; do
    part="${rest%%/*}"
    IFS= read -r -d '' cursor < <(realpath -ez -- "$cursor/$part" 2>/dev/null) || return 45
    [[ "$cursor" == "$root" || "$cursor" == "$root/"* ]] || return 45
    [[ "$rest" == */* ]] || break
    rest="${rest#*/}"
  done
}
directory_manifest() (
  local directory="$1" allow_links="$2" name digest bytes link root
  cd -P -- "$directory" || exit 1
  root="$PWD"
  printf 'veyops-directory-v1\0'
  find . -mindepth 1 -print0 | sort -z | while IFS= read -r -d '' name; do
    if [[ -L "$name" ]]; then
      [[ "$allow_links" == yes ]] || exit 45
      IFS= read -r -d '' link < <(readlink -z -- "$name") || exit 45
      validate_workspace_link "$root" "$name" "$link" || exit 45
      printf 'L\0%s\0%s\0' "$name" "$link"
    elif [[ -d "$name" ]]; then
      printf 'D\0%s\0' "$name"
    elif [[ -f "$name" ]]; then
      digest=$(checksum "$name") || exit 1
      bytes=$(stat -c '%s' -- "$name") || exit 1
      printf 'F\0%s\0%s\0%s\0' "$name" "$digest" "$bytes"
    else
      exit 45
    fi
  done
)
artifact_digest() {
  local kind="$1" path="$2" allow_links="${3:-no}" digest bytes
  if [[ -L "$path" ]]; then return 45; fi
  if [[ "$kind" == FILE ]]; then
    [[ -f "$path" ]] || return 45
    digest=$(checksum "$path") || return 1
    bytes=$(stat -c '%s' -- "$path") || return 1
  else
    [[ -d "$path" ]] || return 45
    digest=$(directory_manifest "$path" "$allow_links" | sha256sum | cut -d' ' -f1) || return $?
    bytes=$(find "$path" -type f -printf '%s\n' | awk '{n += $1} END {printf "%.0f", n}') || return 1
  fi
  printf '%s:%s' "$digest" "$bytes"
}
workspace_entries() {
  local -a selector=( -name .git -o -name .veyops -o -name .env -o -name '.env.*' )
  local exclusion
  for exclusion in "${excludes[@]}"; do selector+=( -o -path "$exclusion" ); done
  find . -mindepth 1 \( "${selector[@]}" \) -prune -o \( -type f -o -type d \) "$@"
}
workspace_manifest() (
  cd -- "$workspace"
  local name digest bytes
  printf 'veyops-directory-v1\0'
  workspace_entries -print0 | sort -z | while IFS= read -r -d '' name; do
    if [[ -L "$name" ]]; then exit 45; fi
    if [[ -d "$name" ]]; then
      printf 'D\0%s\0' "$name"
    elif [[ -f "$name" ]]; then
      digest=$(checksum "$name") || exit 1
      bytes=$(stat -c '%s' -- "$name") || exit 1
      printf 'F\0%s\0%s\0%s\0' "$name" "$digest" "$bytes"
    else
      exit 45
    fi
  done
)
workspace_digest() (
  local digest bytes
  cd -- "$workspace"
  digest=$(workspace_manifest | sha256sum | cut -d' ' -f1) || exit $?
  bytes=$(workspace_entries -type f -printf '%s\n' | awk '{n += $1} END {printf "%.0f", n}') || exit $?
  printf '%s:%s' "$digest" "$bytes"
)
if [[ "$mode" == workspace ]]; then
  [[ ! -L "$workspace" && ! -L "$control" && ! -L "$control/owner" && ! -L "$control/identity" && ! -L "$control/lock" ]] || exit 45
  [[ -r "${workspace%/*}" && -x "${workspace%/*}" ]] || exit 1
  [[ -e "$workspace" ]] || exit 44
  [[ -d "$workspace" && "$(realpath -e -- "$workspace")" == "$workspace" ]] || exit 45
  [[ -d "$control" && "$(realpath -e -- "$control")" == "$control" ]] || exit 45
  [[ -f "$control/lock" && -f "$control/owner" && -f "$control/identity" ]] || exit 45
  exec 9<"$control/lock"
  flock -s 9
  [[ "$(cat -- "$control/owner")" == "$owner" && "$(cat -- "$control/identity")" == "$(stat -c '%d:%i' -- "$workspace")" ]] || exit 45
  workspace_digest
else
  home=$(realpath -e -- "$HOME")
  root="$home/.veyops/artifacts"
  if [[ -L "$home/.veyops" || -L "$root" ]]; then exit 45; fi
  slot="$root/$instance"
  [[ "$slot/payload" == "$expected" ]] || exit 45
  if [[ -L "$slot" || -L "$slot/.owner" || -L "$slot/payload" ]]; then exit 45; fi
  if [[ ! -e "$root" ]]; then exit 44; fi
  [[ -r "$root" && -x "$root" ]] || exit 1
  if [[ ! -e "$slot" ]]; then exit 44; fi
  [[ -d "$slot" && -r "$slot" && -x "$slot" ]] || exit 1
  [[ "$(realpath -e -- "$slot")" == "$slot" ]] || exit 45
  [[ -f "$slot/.owner" ]] || exit 45
  [[ "$(cat -- "$slot/.owner")" == "$owner" ]] || exit 45
  if [[ ! -e "$slot/payload" ]]; then exit 44; fi
  artifact_digest "$kind" "$slot/payload" "$links"
fi
