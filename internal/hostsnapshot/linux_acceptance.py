"""Exercise the production probes in a private Linux PID and mount namespace."""
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time

import proc

ROOT = Path(__file__).resolve().parents[2]
IDENTITY = (ROOT / "internal/mountscan/identity.py").read_text()

def remote_script(path):
    return (ROOT / path).read_text().replace("# VEYOPS_MOUNT_IDENTITY", IDENTITY, 1)


def child_listener():
    ready, writer = os.pipe()
    pid = os.fork()
    if pid == 0:
        os.close(ready)
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            listener.listen()
            os.write(writer, str(listener.getsockname()[1]).encode())
            os.close(writer)
            while True:
                pass
    os.close(writer)
    with os.fdopen(ready) as source:
        return pid, int(source.read())


def stop(pid):
    os.kill(pid, 9)
    os.waitpid(pid, 0)


def process_identity():
    proc.page_size = os.sysconf("SC_PAGE_SIZE")
    pid, port = child_listener()
    try:
        before = proc.processes()
        at = time.monotonic()
        time.sleep(0.45)
        after = proc.processes()
        key = next(k for k in after if k[0] == pid)
        cpu, _ = proc.rank({key: before[key]}, {key: after[key]}, time.monotonic() - at,
                           os.sysconf("SC_CLK_TCK"))
        assert cpu[0]["value"] > 0, cpu
        def port_rows():
            return [r for r in proc.listeners() if r["port"] == port and r["protocol"] == "tcp"]
        ports = port_rows()
        proc.assign_owners(after, ports, time.monotonic())
        assert ports and ports[0]["owner"]["startTicks"] == key[1] and ports[0]["owner"]["pid"] == pid

        reader = os.fork()
        if reader == 0:
            try:
                os.setgroups([])
                os.setgid(65534)
                os.setuid(65534)
                partial = port_rows()
                proc.issues.clear()
                proc.assign_owners({key: after[key]}, partial, time.monotonic())
                assert partial and partial[0]["owner"] is None and "OWNER_PARTIAL" in proc.issues
            except BaseException:
                import traceback
                traceback.print_exc()
                os._exit(1)
            os._exit(0)
        assert os.waitpid(reader, 0)[1] == 0
    finally:
        stop(pid)
    Path("/proc/sys/kernel/ns_last_pid").write_text(str(pid - 1))
    reused, _ = child_listener()
    try:
        current = proc.processes()
        assert reused == pid and key not in current and not proc.same_process(*key)
        cpu, _ = proc.rank(after, current, 1, os.sysconf("SC_CLK_TCK"))
        assert all(p["pid"] != reused for p in cpu)
    finally:
        stop(reused)


def mount_replacement():
    probe = remote_script("internal/mountscan/scan.py")
    with tempfile.TemporaryDirectory() as root:
        def mount():
            subprocess.run(["mount", "-t", "tmpfs", "-o", "size=2m", "tmpfs", root], check=True)

        def unmount():
            subprocess.run(["umount", root], check=True)

        mount()
        try:
            fields = next(line.split() for line in Path("/proc/self/mountinfo").read_text().splitlines()
                          if line.split()[4] == root)
            entry = Path(root) / "owned"
            entry.write_bytes(b"x" * 8192)
            metrics = subprocess.check_output(["sh", "-c", remote_script("internal/control/linux_metrics.sh")], text=True)
            samples = metrics.split("@mountKeys\n", 1)[1].split("@net", 1)[0].splitlines()
            key = dict(row.split() for row in samples)[fields[0]]
            request = json.dumps(dict(mount=root, id=fields[0], device=fields[2], mountKey=key, paths=[str(entry)],
                                      registeredImages=False))

            def scan():
                return json.loads(subprocess.check_output([sys.executable, "-I", "-S", "-c", probe, request],
                                                          input=b"null"))

            assert scan()["rows"][0]["bytes"] >= 8192
        finally:
            unmount()
        mount()
        try:
            assert scan() == {"changed": True}
        finally:
            unmount()


if __name__ == "__main__":
    if os.getpid() != 1 or os.getuid() != 0:
        raise SystemExit("run as init inside a new root-owned PID and mount namespace")
    process_identity()
    mount_replacement()
