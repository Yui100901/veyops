set -e
export LC_ALL=C
test "$(uname -s)" = Linux
echo @boot
cat /proc/sys/kernel/random/boot_id
echo @uptime
cat /proc/uptime
echo @cpu
head -n 1 /proc/stat
echo @load
cat /proc/loadavg
echo @memory
cat /proc/meminfo
echo @disk
disks=$(df -Pk)
printf '%s\n' "$disks"
echo @mounts
awk '{print $1, $3, $5, ($6 ~ /(^|,)ro(,|$)/ ? "ro" : "rw")}' /proc/self/mountinfo || true
echo @mountKeys
if command -v python3 >/dev/null 2>&1; then
  printf '%s\n' "$disks" | python3 -I -S /dev/fd/3 3<<'VEYOPS_PY' 2>/dev/null || true
# VEYOPS_MOUNT_IDENTITY
import re, sys
targets = set()
for line in sys.stdin:
    match = re.match(r"^.+?\s+\d+\s+\d+\s+-?\d+\s+\d+%\s+(/.*)$", line.rstrip("\n"))
    if match and len(targets) < 256:
        targets.add(match[1])
with open("/proc/self/mountinfo", encoding="utf-8", errors="replace") as f:
    for line in f:
        fields = line.split()
        path = re.sub(r"\\([0-7]{3})", lambda m: chr(int(m[1], 8)), fields[4])
        if path in targets:
            key = mount_key(path)
            if key:
                print(fields[0], key)
VEYOPS_PY
fi
echo @net
cat /proc/net/dev
echo @index
for iface in /sys/class/net/*; do
  idx=$(cat "$iface/ifindex" 2>/dev/null) || continue
  printf '%s %s\n' "$(basename "$iface")" "$idx"
done
