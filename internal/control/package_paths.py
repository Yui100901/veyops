"""Classify paths visible to the SSH account without following links or opening file contents."""
import errno
import json
import os
import stat
import sys

def classify(path):
    parts = path.split("/")[1:]
    if not path.startswith("/") or not parts or any(p in ("", ".", "..") for p in parts):
        return "UNSAFE"
    parent = os.open("/", os.O_PATH | os.O_DIRECTORY)
    try:
        for part in parts[:-1]:
            child = os.open(part, os.O_PATH | os.O_NOFOLLOW | os.O_DIRECTORY, dir_fd=parent)
            os.close(parent)
            parent = child
        last = parts[-1]
        info = os.stat(last, dir_fd=parent, follow_symlinks=False)
        if stat.S_ISREG(info.st_mode):
            return "FILE"
        if not stat.S_ISDIR(info.st_mode):
            return "UNSAFE"
        fd = os.open(last, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
        try:
            if not os.path.samestat(info, os.fstat(fd)):
                return "UNKNOWN"
            with os.scandir(fd) as entries:
                return "EMPTY" if next(entries, None) is None else "NONEMPTY"
        finally:
            os.close(fd)
    except FileNotFoundError:
        return "MISSING"
    except OSError as e:
        return "UNSAFE" if e.errno in (errno.ENOTDIR, errno.ELOOP) else "UNKNOWN"
    finally:
        os.close(parent)

print(json.dumps([classify(p) for p in json.load(sys.stdin)]))
