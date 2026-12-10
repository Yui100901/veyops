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
df -Pk
echo @mounts
awk '{print $1, $3, $5, ($6 ~ /(^|,)ro(,|$)/ ? "ro" : "rw")}' /proc/self/mountinfo || true
echo @net
cat /proc/net/dev
echo @index
for iface in /sys/class/net/*; do
  idx=$(cat "$iface/ifindex" 2>/dev/null) || continue
  printf '%s %s\n' "$(basename "$iface")" "$idx"
done
