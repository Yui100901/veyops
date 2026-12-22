set -eu
umask 077
export LC_ALL=C GIT_TERMINAL_PROMPT=0 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
IFS= read -r VEYOPS_GIT_USER
IFS= read -r VEYOPS_GIT_PASS
unset GIT_DIR GIT_WORK_TREE GIT_CONFIG GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_SSH GIT_SSH_COMMAND GIT_ASKPASS SSH_ASKPASS
export GIT_LFS_SKIP_SMUDGE=1
tmp='' known=''
cleanup_git() {
  if test -n "$known"; then rm -f -- "$known"; fi
  if test -n "$tmp"; then rm -rf -- "$tmp"; fi
}
trap cleanup_git EXIT
case "$2" in
  ssh://git@*|git@*)
    command -v ssh >/dev/null
    test -S "$SSH_AUTH_SOCK"
    known=$(mktemp /tmp/veyops-git-host.XXXXXXXXXX)
    printf 'veyops-git %s\n' "$VEYOPS_GIT_USER" >"$known"
    unset VEYOPS_GIT_USER VEYOPS_GIT_PASS
    export GIT_SSH_VARIANT=ssh
    GIT_SSH_COMMAND="ssh -F /dev/null -o IdentityFile=none -o BatchMode=yes -o StrictHostKeyChecking=yes -o HostKeyAlias=veyops-git -o HostKeyAlgorithms=ssh-ed25519 -o CheckHostIP=no -o UserKnownHostsFile=$known -o GlobalKnownHostsFile=/dev/null -o UpdateHostKeys=no -o ForwardAgent=no -o PreferredAuthentications=publickey -o ConnectTimeout=10"
    export GIT_SSH_COMMAND
    ;;
  *) export VEYOPS_GIT_USER VEYOPS_GIT_PASS ;;
esac
git_safe() {
  if test -n "$known"; then
    git -c core.hooksPath=/dev/null -c protocol.allow=never -c protocol.ssh.allow=always "$@"
    return
  fi
  git -c core.hooksPath=/dev/null -c protocol.allow=never -c protocol.http.allow=always -c protocol.https.allow=always \
    -c http.followRedirects=false -c credential.helper= \
    -c 'credential.helper=!f() { test "$1" = get || exit 0; printf "username=%s\npassword=%s\n" "$VEYOPS_GIT_USER" "$VEYOPS_GIT_PASS"; }; f' "$@"
}
action=$1 url=$2 mode=$3 selected=$4 event_ref=$5 event_sha=$6 staging=$7 depth=$8 file=$9
branch='' tag='' sha='' pinned=false shallow=false
case "$mode" in
  BRANCH)
    branch=$selected
    if test -z "$branch"; then
      head=$(git_safe ls-remote --symref -- "$url" HEAD)
      branch=$(printf '%s\n' "$head" | awk '$1=="ref:" && $3=="HEAD" && $2 ~ /^refs\/heads\// {print substr($2,12)}')
    fi
    git check-ref-format "refs/heads/$branch"
    ref=refs/heads/$branch
    refs=$(git_safe ls-remote --exit-code -- "$url" "$ref")
    sha=$(printf '%s\n' "$refs" | awk -v r="$ref" '$2==r{print $1}')
    if test "$event_ref" = "$ref" && test -n "$event_sha"; then sha=$event_sha; pinned=true; fi
    ;;
  TAG)
    tag=$selected
    git check-ref-format "refs/tags/$tag"
    ref=refs/tags/$tag
    refs=$(git_safe ls-remote --exit-code -- "$url" "$ref" "$ref^{}")
    sha=$(printf '%s\n' "$refs" | awk -v r="$ref" '$2==r{t=$1} $2==r"^{}"{p=$1} END{print p?p:t}')
    ;;
  COMMIT)
    sha=$selected
    if test "$event_sha" = "$sha"; then
      case "$event_ref" in refs/heads/*) if git check-ref-format "$event_ref"; then branch=${event_ref#refs/heads/}; pinned=true; fi;; esac
    fi
    ;;
  *) exit 1 ;;
esac
case "$sha" in *[!0-9a-f]*|'') exit 1;; esac
case ${#sha} in 40) format=sha1;; 64) format=sha256;; *) exit 1;; esac
if test "$action" = checkout || test "$mode" = COMMIT || test "$pinned" = true; then
  if test "$action" = checkout; then
    test "$(realpath -e -- "$staging")" = "$staging"
    mkdir -- "$staging/repo"
    cd -P -- "$staging/repo"
  else
    tmp=$(mktemp -d)
    cd -- "$tmp"
  fi
  git_safe -c init.defaultBranch=unborn init -q --object-format="$format"
  set -- --depth=1
  if test "$action" = checkout && test "$depth" = full; then set --; fi
  if ! git_safe fetch -q --no-tags "$@" -- "$url" "$sha"; then
    # Some servers only advertise ref tips. Recover a reachable older commit
    # without putting the branch's newer tip into the confirmed workspace.
    (
      objects=$(mktemp -d)
      trap 'rm -rf -- "$objects"' EXIT
      git_safe init -q --bare --object-format="$format" "$objects"
      git_safe -C "$objects" fetch -q --no-tags -- "$url" \
        '+refs/heads/*:refs/heads/*' '+refs/tags/*:refs/tags/*'
      git_safe -C "$objects" update-ref refs/veyops/confirmed "$sha"
      git_safe -c protocol.file.allow=always fetch -q --no-tags "$@" -- "$objects" refs/veyops/confirmed
    )
  fi
  test "$(git_safe rev-parse 'FETCH_HEAD^{commit}')" = "$sha"
  if test "$action" = checkout; then
    git_safe -c advice.detachedHead=false checkout -q --detach "$sha"
    test "$(git_safe rev-parse HEAD)" = "$sha"
    shallow=$(git_safe rev-parse --is-shallow-repository)
  fi
fi
printf '%s\n' "$sha" "$branch" "$tag" "$pinned" "$shallow"

if test "$action" = file; then
  tree=$sha remaining=$file
  while :; do
    part=${remaining%%/*}
    entry=$(git_safe --literal-pathspecs ls-tree "$tree" -- "$part")
    if test -z "$entry"; then printf 'missing\n'; exit 0; fi
    header=$(printf '%s\n' "$entry" | cut -f1)
    mode=${header%% *} object=${header##* }
    if test "$part" = "$remaining"; then
      case "$mode" in 100644|100755) ;; *) exit 1;; esac
      size=$(git_safe cat-file -s "$object")
      test "$size" -le 65536
      # Keep the decrypted blob out of temporary plain-text files. Validate
      # the stream length before returning it over the authenticated channel.
      content=$(git_safe cat-file blob "$object" | base64 -w0)
      test "$(printf '%s' "$content" | base64 -d | wc -c)" -eq "$size"
      printf 'blob:%s\n' "$content"
      break
    fi
    test "$mode" = 040000
    tree=$object remaining=${remaining#*/}
  done
fi
