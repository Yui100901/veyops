# A mountinfo ID can be recycled after unmount. Linux 6.8+ exposes a
# boot-unique mount ID through statx. Older kernels may expose a filesystem ID.
import ctypes
import os
import struct

_statx = getattr(ctypes.CDLL(None), "statx", None)
def mount_key(path):
    if _statx is not None:
        data = ctypes.create_string_buffer(256)  # Linux struct statx UAPI
        unique = 0x4000  # STATX_MNT_ID_UNIQUE
        if _statx(-100, os.fsencode(path), 0x4800, unique, data) == 0:
            if struct.unpack_from("=I", data)[0] & unique:
                return "mnt:" + str(struct.unpack_from("=Q", data, 144)[0])
    try:
        fsid = os.statvfs(path).f_fsid
        return "fs:" + str(fsid) if fsid else None
    except (OSError, AttributeError):
        return None
