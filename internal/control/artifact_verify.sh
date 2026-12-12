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
