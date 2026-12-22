"""Read an authenticated manifest and bytes from the worker. No HTTP or Git credentials."""
import hashlib
import json
import os
import stat
import sys

stream = sys.stdin.buffer
config = json.loads(stream.readline(2 << 20))
dirs = os.O_DIRECTORY | os.O_RDONLY | os.O_NOFOLLOW
root = os.open(config["directory"], dirs)
staged = []
total = 0


def identity(info):
    return (info.st_dev, info.st_ino, info.st_size, info.st_ctime_ns, info.st_mtime_ns)


def prepare(entry):
    global total
    parts = entry["path"].split("/")
    if any(p in ("", ".", "..") or p.lower() == ".git" for p in parts):
        raise ValueError()
    name = parts.pop()
    folder = os.dup(root)
    temp = None
    try:
        for part in parts:
            child = os.open(part, dirs, dir_fd=folder)
            os.close(folder)
            folder = child
        pointer = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=folder)
        with os.fdopen(pointer, "rb") as file:
            old = os.fstat(file.fileno())
            if not stat.S_ISREG(old.st_mode) or old.st_nlink != 1 or old.st_size > 1024:
                raise ValueError()
            if hashlib.sha256(file.read(1025)).hexdigest() != entry["pointerSha"]:
                raise ValueError()
        candidate = ".veyops-lfs-" + os.urandom(16).hex()
        fd = os.open(candidate, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=folder)
        temp = candidate
        left = entry["size"]
        digest = hashlib.sha256()
        with os.fdopen(fd, "wb") as target:
            while left:
                data = stream.read(min(65536, left))
                if not data:
                    raise EOFError()
                target.write(data)
                digest.update(data)
                left -= len(data)
            if digest.hexdigest() != entry["oid"]:
                raise ValueError()
            os.fchmod(target.fileno(), old.st_mode & 0o700)
        total += entry["size"]
        staged.append((folder, temp, name, identity(old)))
    except BaseException:
        if temp:
            os.unlink(temp, dir_fd=folder)
        os.close(folder)
        raise


try:
    for item in config["files"]:
        prepare(item)
    # The worker confirms its independent hashes and the current lease.
    if stream.read(2) != b"\x00":
        raise ValueError()
    for folder, temp, name, old in staged:
        if identity(os.stat(name, dir_fd=folder, follow_symlinks=False)) != old:
            raise ValueError()
        os.replace(temp, name, src_dir_fd=folder, dst_dir_fd=folder)
    print("LFS", len(staged), total)
finally:
    for folder, temp, _, _ in staged:
        try:
            os.unlink(temp, dir_fd=folder)
        except FileNotFoundError:
            pass
        os.close(folder)
    os.close(root)
