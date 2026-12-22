# Invoked as python3 -I -S on the selected host. All wire data goes to a
# private SSH channel. Never execute a lock file or extract a package.
import base64
import hashlib
import json
import os
import re
import shutil
import stat
import sys

op, tool, lock, root, cap, identity = sys.argv[1:]
cap = int(cap)
os.umask(0o077)
component = re.compile(r"[a-zA-Z0-9_][a-zA-Z0-9_.+-]{0,159}")


def require(ok):
    if not ok:
        raise ValueError("invalid cache data")


def valid(path):
    parts = path.split("/")
    return len(path) <= 300 and len(parts) <= 20 and all(component.fullmatch(p) for p in parts)


def open_dir(parent, name):
    return os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_DIRECTORY, dir_fd=parent)


def regular(parent, name, dev):
    st = os.stat(name, dir_fd=parent, follow_symlinks=False)
    require(stat.S_ISREG(st.st_mode) and st.st_nlink == 1 and dev == st.st_dev)
    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
    require(os.path.samestat(st, os.fstat(fd)))
    return os.fdopen(fd, "rb")


def probe():
    require(sys.platform == "linux" and os.path.isfile("/proc/self/mountinfo"))
    require(valid(lock))
    folder = open_dir(None, ".")
    dev = os.fstat(folder).st_dev
    for part in lock.split("/")[:-1]:
        folder = open_dir(folder, part)
        require(os.fstat(folder).st_dev == dev)
    with regular(folder, lock.split("/")[-1], dev) as f:
        data = f.read(4194305)
    require(0 < len(data) <= 4194304)
    pins = set()
    if tool == "MAVEN":
        for line in data.decode("utf-8").splitlines():
            if re.fullmatch(r"[0-9a-f]{64}\s+\*?[a-zA-Z0-9_./+-]+\.jar", line):
                pins.add(line[:64])
    elif tool == "NUGET":
        for packages in json.loads(data)["dependencies"].values():
            for obj in packages.values():
                if "contentHash" in obj:
                    pins.add(base64.b64decode(obj["contentHash"], validate=True).hex())
    elif tool == "NPM":
        for pkg in json.loads(data)["packages"].values():
            value = pkg.get("integrity", "")
            if value.startswith("sha512-"):
                pins.add(base64.b64decode(value[7:], validate=True).hex())
    require(len(pins) <= 8192)
    key = hashlib.sha256(data + b"\0" + os.uname().sysname.encode() + b"\0" + os.uname().machine.encode())
    print(json.dumps({"key": key.hexdigest(), "pins": sorted(pins)}))


def restore():
    raw = sys.stdin.buffer
    limit = cap
    for _ in range(8193):
        row = raw.readline(332)
        if row == b"0 end\n":
            return
        length, path = row.decode("ascii").rstrip("\n").split(" ", 1)
        n = int(length)
        require(valid(path) and 4 <= n <= limit)
        limit -= n
        parts = path.split("/")
        parent = open_dir(None, root)
        try:
            for part in parts[:-1]:
                try:
                    os.mkdir(part, mode=0o700, dir_fd=parent)
                except FileExistsError:
                    pass
                sub = open_dir(parent, part)
                os.close(parent)
                parent = sub
            fd = os.open(parts[-1], os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=parent)
            with os.fdopen(fd, "wb") as out:
                while n:
                    chunk = raw.read(min(n, 65536))
                    require(chunk)
                    out.write(chunk)
                    n -= len(chunk)
        finally:
            os.close(parent)
    raise ValueError("too many files")


def save():
    allowed = set(json.load(sys.stdin))
    base = os.stat(root, follow_symlinks=False)
    remaining = cap - 6
    count = 0
    seen = 0
    out = sys.stdout.buffer
    for folder, dirs, names, parent in os.fwalk(root, follow_symlinks=False):
        require(os.fstat(parent).st_dev == base.st_dev)
        seen += len(dirs) + len(names)
        require(seen <= 50000)
        dirs[:] = [d for d in dirs if component.fullmatch(d)]
        for name in names:
            path = os.path.relpath(os.path.join(folder, name), root)
            if not valid(path):
                continue
            if tool == "NPM" and not path.startswith("_cacache/content-v2/sha512/"):
                continue
            if tool == "MAVEN" and not path.endswith(".jar"):
                continue
            if tool == "NUGET" and not path.endswith(".nupkg"):
                continue
            with regular(parent, name, base.st_dev) as f:
                n = os.fstat(f.fileno()).st_size
                header = ("%d %s\n" % (n, path)).encode("ascii")
                if n < 4 or n + len(header) > remaining:
                    continue
                h = hashlib.sha256() if tool == "MAVEN" else hashlib.sha512()
                for chunk in iter(lambda: f.read(65536), b""):
                    h.update(chunk)
                value = h.hexdigest()
                if value not in allowed:
                    continue
                if tool == "NPM" and path != "_cacache/content-v2/sha512/%s/%s/%s" % (value[:2], value[2:4], value[4:]):
                    continue
                count += 1
                require(count <= 8192)
                out.write(header)
                f.seek(0)
                shutil.copyfileobj(f, out, length=65536)
                remaining -= n + len(header)
    out.write(b"0 end\n")


if op == "probe":
    probe()
else:
    require(re.fullmatch(r"/tmp/veyops-deps-[a-f0-9]{32}", root))
    require(os.path.realpath("/tmp") == "/tmp" and root != os.getcwd())
    require(shutil.rmtree.avoids_symlink_attacks)
    if op == "restore":
        os.mkdir(root, 0o700)
        try:
            restore()
            st = os.stat(root, follow_symlinks=False)
            print("%d:%d" % (st.st_dev, st.st_ino))
        except Exception:
            shutil.rmtree(root)
            raise
    else:
        st = os.stat(root, follow_symlinks=False)
        require(identity == "%d:%d" % (st.st_dev, st.st_ino))
        require(stat.S_ISDIR(st.st_mode) and st.st_uid == os.getuid() and (st.st_mode & 0o077) == 0)
        # A nested mount must never be traversed during collection or cleanup.
        with open("/proc/self/mountinfo", encoding="utf-8") as mounts:
            require(not any(row.split()[4].startswith(root) for row in mounts))
        try:
            if op == "save":
                save()
        finally:
            shutil.rmtree(root)
