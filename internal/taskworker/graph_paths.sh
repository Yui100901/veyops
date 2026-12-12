# All host-side values are supplied on the private stdin channel. No project
# variable (PATH, BASH_ENV, etc.) is exported into this management script.
unset CDPATH
umask 077
home=$(realpath -e -- "$HOME")
root="$home/.veyops/artifacts"
[[ ! -L "$home/.veyops" && ! -L "$root" ]]
[[ "$parent" == /* && "$parent" != */../* && "$parent" != */./* ]]
work="$parent/$run"
if [[ "$first" == yes ]]; then
  mkdir -p -- "$parent"
  [[ "$(realpath -e -- "$parent")" == "$parent" ]]
  mkdir -- "$work"
  : > "$work/$marker"
fi
[[ "$(realpath -e -- "$work")" == "$work" && -d "$work" && ! -L "$work" ]]
[[ -f "$work/$marker" && ! -L "$work/$marker" ]]
mkdir -p -- "$root"
[[ "$(realpath -e -- "$root")" == "$root" ]]
# Isolate concurrent initializations of a staged input on sibling builds.
exec 9<"$work/$marker"
flock -x 9
check_slot() {
  [[ -d "$slot" && ! -L "$slot" && "$(realpath -e -- "$slot")" == "$slot" ]]
  [[ -f "$slot/.owner" && ! -L "$slot/.owner" && "$(cat -- "$slot/.owner")" == "$owner" ]]
  [[ -f "$slot/.digest" && ! -L "$slot/.digest" ]]
  measured=$(artifact_digest "$kind" "$slot/payload" "$links")
  [[ "$(cat -- "$slot/.digest")" == "$measured" ]]
}
stage_input() (
  local instance="$1" kind="$2" owner="$3" expected="$4" receipt="$5" links="$6"
  local slot="$root/$instance" dest="$work/.veyops/inputs/$instance" measured
  [[ "$slot/payload" == "$expected" ]]
  check_slot
  [[ "$measured" == "$receipt" ]]
  [[ ! -L "$work/.veyops" && ! -L "$work/.veyops/inputs" && ! -L "$dest" ]]
  if [[ ! -e "$dest" ]]; then
    mkdir -p -- "$work/.veyops/inputs"
    mkdir -- "$dest"
    cp -a -- "$slot/payload" "$dest/payload"
  fi
  [[ "$(realpath -e -- "$dest")" == "$dest" ]]
  [[ "$(artifact_digest "$kind" "$dest/payload" "$links")" == "$receipt" ]]
)
capture_path() (
  local instance="$1" kind="$2" owner="$3" relative="$4"
  local slot="$root/$instance" source="$work" stage measured original links=no
  if [[ "$relative" == . ]]; then
    [[ "$kind" == DIRECTORY ]]
    links=yes
  else
    source="$work/$relative"
  fi
  [[ -e "$source" && ! -L "$source" && "$(realpath -e -- "$source")" == "$source" ]]
  if [[ -e "$slot" || -L "$slot" ]]; then
    check_slot
  else
    stage=$(mktemp -d -- "$root/.staging-$instance-XXXXXXXX")
    trap '[[ -z "$stage" || ! -d "$stage" || -L "$stage" ]] || rm -rf -- "$stage"' EXIT
    printf '%s' "$owner" > "$stage/.owner"
    if [[ "$kind" == FILE ]]; then
      original=$(artifact_digest FILE "$source")
      cp -a -- "$source" "$stage/payload"
    elif [[ "$links" == yes ]]; then
      original=$(skip_control=yes artifact_digest DIRECTORY "$source" yes)
      mkdir -- "$stage/payload"
      ( cd -P -- "$source"
        skip_control=yes directory_entries -print0 | tar --null --no-recursion --hard-dereference -T - -cf -
      ) | tar --no-same-owner --no-same-permissions -xf - -C "$stage/payload"
    else
      [[ -d "$source" ]]
      workspace="$source"
      excludes=()
      original=$(workspace_digest)
      mkdir -- "$stage/payload"
      ( cd -P -- "$source"
        invalid=$(find . \( -name .git -o -name .veyops -o -name .env -o -name '.env.*' \) -prune -o ! \( -type f -o -type d \) -printf x -quit)
        [[ -z "$invalid" ]]
        workspace_entries -print0 | tar --null --no-recursion --hard-dereference -T - -cf -
      ) | tar --no-same-owner --no-same-permissions -xf - -C "$stage/payload"
    fi
    measured=$(artifact_digest "$kind" "$stage/payload" "$links")
    [[ "$measured" == "$original" ]]
    printf '%s' "$measured" > "$stage/.digest"
    mv -Tn -- "$stage" "$slot"
    [[ ! -e "$stage" ]]
    stage=''
  fi
  printf '%s\n%s\n' "$slot/payload" "$measured"
)
restore_workspace() (
  local instance="$1" owner="$2" expected="$3" receipt="$4" kind=DIRECTORY links=yes
  local slot="$root/$instance" measured
  [[ "$first" == yes && "$slot/payload" == "$expected" ]]
  check_slot
  [[ "$measured" == "$receipt" ]]
  # The fresh run owns its own marker and input directory. Never let an old
  # tree replace either, even when the archived path is a dangling symlink.
  [[ ! -e "$slot/payload/.veyops" && ! -L "$slot/payload/.veyops" ]]
  [[ ! -e "$slot/payload/$marker" && ! -L "$slot/payload/$marker" ]]
  tar --hard-dereference -cf - -C "$slot/payload" . |
    tar --no-same-owner --no-same-permissions -xf - -C "$work"
  [[ "$(skip_control=yes artifact_digest DIRECTORY "$work" yes)" == "$receipt" ]]
)
