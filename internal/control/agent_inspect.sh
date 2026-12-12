export LC_ALL=C NPM_CONFIG_UPDATE_NOTIFIER=false
printf 'uid=%s\n' "$(id -u)"
printf 'os=%s\n' "$(awk -F= '$1=="ID" {gsub(/"/,"",$2);print $2;exit}' /etc/os-release 2>/dev/null)"
printf 'init=%s\n' "$(cat /proc/1/comm 2>/dev/null)"
for tool in apt-get dnf yum zypper apk pacman systemctl git curl docker node npm corepack nginx java go rustc python3; do
  if command -v "$tool" >/dev/null 2>&1; then printf '%s=available\n' "$tool"; fi
done
df -Pk / | awk 'NR==2 {sub(/%$/, "", $5); printf "diskTotalKiB=%s\ndiskUsedKiB=%s\nfreeKiB=%s\ndiskUsePercent=%s\n",$2,$3,$4,$5}'
if command -v ps >/dev/null 2>&1 && ps -eo comm=,args= | awk '
  $1 ~ /^(apt|apt-get|dpkg)$/ { busy = 1 }
  $1 ~ /^unattended-upgr(ade)?$/ && $0 !~ /unattended-upgrade-shutdown[[:space:]]+--wait-for-signal([[:space:]]|$)/ { busy = 1 }
  END { exit !busy }
'; then
  printf 'packageActivity=busy\n'
fi
if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet nginx; then printf 'nginxActive=available\n'; fi
if command -v dpkg-query >/dev/null && dpkg-query -W -f='${db:Status-Abbrev}\n' docker-compose-plugin docker-compose-v2 2>/dev/null | grep -q '^ii'; then printf 'compose=available\n'; fi
if command -v timeout >/dev/null 2>&1; then
  if command -v node >/dev/null 2>&1; then printf 'nodeVersion=%s\n' "$(timeout 3 node --version 2>/dev/null | head -1)"; fi
  if command -v npm >/dev/null 2>&1; then printf 'npmVersion=%s\n' "$(timeout 3 npm --version 2>/dev/null | head -1)"; fi
fi
printf 'probeComplete=1\n'
