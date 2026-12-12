# graphFileScript authenticated and locked this workspace. All archive headers
# have been regenerated from a verified private root on the manager.
if [[ "$history" == true ]]; then
  [[ "$kind" == DIRECTORY ]]
  tar --no-same-owner --no-same-permissions -xzf - -C "$work"
  [[ "$(skip_control=yes artifact_digest DIRECTORY "$work" "$links")" == "$receipt" ]]
else
  dest="$work/.veyops/inputs/$instance"
  [[ ! -L "$work/.veyops" && ! -L "$work/.veyops/inputs" && ! -L "$dest" ]]
  mkdir -p -- "$work/.veyops/inputs"
  [[ "$(realpath -e -- "$work/.veyops/inputs")" == "$work/.veyops/inputs" ]]
  stage=$(mktemp -d -- "$work/.veyops/inputs/.transfer-$instance-XXXXXXXX")
  trap '[[ -z "$stage" || ! -d "$stage" || -L "$stage" ]] || rm -rf -- "$stage"' EXIT
  if [[ "$kind" == FILE ]]; then
    cat > "$stage/payload"
    if [[ "$executable" == true ]]; then chmod u+x -- "$stage/payload"; fi
  else
    mkdir -- "$stage/payload"
    tar --no-same-owner --no-same-permissions -xzf - -C "$stage/payload"
  fi
  [[ "$(artifact_digest "$kind" "$stage/payload" "$links")" == "$receipt" ]]
  if [[ ! -e "$dest" ]]; then
    mv -Tn -- "$stage" "$dest"
    [[ ! -e "$stage" ]]
    stage=''
  fi
  [[ "$(realpath -e -- "$dest")" == "$dest" ]]
  [[ "$(artifact_digest "$kind" "$dest/payload" "$links")" == "$receipt" ]]
fi
