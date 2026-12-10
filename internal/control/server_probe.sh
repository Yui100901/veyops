uname -srm
if test -r /etc/os-release; then sed -n 's/^PRETTY_NAME=/VEYOPS_OS=/p' /etc/os-release | head -n 1; fi
if test -r /proc/loadavg; then awk '{printf "VEYOPS_LOAD=%s %s %s\n",$1,$2,$3}' /proc/loadavg; fi
if test -r /proc/meminfo; then awk '/^MemTotal:/ {total=$2} /^MemAvailable:/ {available=$2} END {if (total && available != "") printf "VEYOPS_MEM=%s %s\n",total,available}' /proc/meminfo; fi
LC_ALL=C df -Pk / 2>/dev/null | awk 'NR==2 {printf "VEYOPS_DISK=%s %s\n",$2,$4}'
uptime 2>/dev/null || true
