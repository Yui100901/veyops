check_slot() {
  [[ -d "$slot" && ! -L "$slot" && "$(realpath -e -- "$slot")" == "$slot" ]]
  [[ -f "$slot/.owner" && ! -L "$slot/.owner" && "$(cat -- "$slot/.owner")" == "$owner" ]]
  [[ -f "$slot/.digest" && ! -L "$slot/.digest" ]]
  measured=$(artifact_digest "$kind" "$slot/payload" "$links")
  [[ "$(cat -- "$slot/.digest")" == "$measured" ]]
}
