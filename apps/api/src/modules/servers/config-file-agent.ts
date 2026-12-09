// Linux helper sent as a fixed SSH command. All variable input, including file contents,
// travels on stdin. Each invocation operates on exactly one explicitly selected path.
export const configFileAgent = String.raw`
import configparser, ctypes, errno, fcntl, hashlib, json, os, re, stat, sys

LIMIT = 256 * 1024
VAULT = ".veyops-config-state"
DIRECTORY = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
READ = os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW
MISSING = {"state": "MISSING", "digest": None, "identity": None}

class Problem(Exception):
    pass

def stop(code):
    raise Problem(code)

def digest(data):
    return hashlib.sha256(data).hexdigest()

def external_path(path):
    if not isinstance(path, str) or not path.startswith("/") or len(os.fsencode(path)) > 4096:
        stop("UNSAFE")
    parts = path[1:].split("/")
    if (any(p in ("", ".", "..", VAULT) for p in parts) or parts[0] in ("dev", "proc", "sys")
            or re.search(r"[\x00-\x1f\x7f]", path)):
        stop("UNSAFE")
    return parts

def parent_of(parts):
    fd = os.open("/", DIRECTORY)
    try:
        for part in parts[:-1]:
            child = os.open(part, DIRECTORY, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd
    except BaseException:
        os.close(fd)
        raise

def inode(fd):
    s = os.fstat(fd)
    return [s.st_dev, s.st_ino]

def verify_parent(parts, fd):
    try:
        other = parent_of(parts)
    except OSError:
        stop("CONFLICT")
    try:
        if inode(other) != inode(fd):
            stop("CONFLICT")
    finally:
        os.close(other)

def file_fields(s):
    return [s.st_dev, s.st_ino, s.st_mode, s.st_uid, s.st_gid, s.st_size, s.st_mtime_ns, s.st_nlink]

def snapshot(parent, name, content=False, attributes=False):
    try:
        # Check the type before open: a device may perform I/O even in nonblocking mode.
        entry = os.stat(name, dir_fd=parent, follow_symlinks=False)
    except FileNotFoundError:
        view = dict(MISSING)
        view["token"] = digest(json.dumps([inode(parent), None]).encode())
        return view
    if not stat.S_ISREG(entry.st_mode):
        stop("UNSAFE")
    if entry.st_size > LIMIT:
        stop("TOO_LARGE")
    try:
        fd = os.open(name, READ, dir_fd=parent)
    except FileNotFoundError:
        stop("CHANGED")
    try:
        before = os.fstat(fd)
        if not stat.S_ISREG(before.st_mode) or (before.st_dev, before.st_ino) != (entry.st_dev, entry.st_ino):
            stop("CHANGED")
        with os.fdopen(fd, "rb", closefd=False) as f:
            data = f.read(LIMIT + 1)
        if len(data) > LIMIT:
            stop("TOO_LARGE")
        try:
            text = data.decode("utf-8")
        except UnicodeDecodeError:
            stop("UNSUPPORTED")
        if not is_text(text):
            stop("UNSUPPORTED")
        attrs = {}
        if attributes:
            for attr in os.listxattr(fd):
                if attr in ("system.posix_acl_access", "security.selinux"):
                    attrs[attr] = os.getxattr(fd, attr)
                if attr == "security.capability":
                    stop("UNSAFE")
        latest = os.stat(name, dir_fd=parent, follow_symlinks=False)
        if file_fields(latest) != file_fields(before) or latest.st_ctime_ns != before.st_ctime_ns:
            stop("CHANGED")
        sha = digest(data)
        ident = file_fields(before) + [sha]
        view = {"state": "PRESENT", "identity": ident, "digest": sha,
                "token": digest(json.dumps([inode(parent), ident, before.st_ctime_ns]).encode())}
        if content:
            view["content"] = text
        if attributes:
            view["attrs"] = attrs
        return view
    finally:
        os.close(fd)

def private_dir(parent, name, create):
    if create:
        try:
            os.mkdir(name, 0o700, dir_fd=parent)
            os.fsync(parent)
        except FileExistsError:
            pass
    fd = os.open(name, DIRECTORY, dir_fd=parent)
    st = os.fstat(fd)
    if st.st_uid != os.geteuid() or stat.S_IMODE(st.st_mode) != 0o700:
        os.close(fd)
        stop("UNSAFE")
    return fd

def remove_if_exists(parent, name):
    try:
        os.unlink(name, dir_fd=parent)
    except FileNotFoundError:
        pass

def private_file(parent, name, data, source=None):
    fd = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=parent)
    with os.fdopen(fd, "wb") as stream:
        stream.write(data)
        stream.flush()
        if source is not None and source["state"] == "PRESENT":
            ident = source["identity"]
            uid, gid, mode = ident[3], ident[4], stat.S_IMODE(ident[2])
            if mode & (stat.S_ISUID | stat.S_ISGID) or ident[7] != 1:
                stop("UNSAFE")
            now = os.fstat(fd)
            if (uid, gid) != (now.st_uid, now.st_gid):
                os.fchown(fd, uid, gid)
            os.fchmod(fd, mode)
            for attr, val in source["attrs"].items():
                if attr not in os.listxattr(fd) or os.getxattr(fd, attr) != val:
                    os.setxattr(fd, attr, val)
            if "system.posix_acl_access" not in source["attrs"] and "system.posix_acl_access" in os.listxattr(fd):
                os.removexattr(fd, "system.posix_acl_access")
        os.fsync(fd)

def receipt(op):
    try:
        fd = os.open("receipt", READ, dir_fd=op)
    except FileNotFoundError:
        return None
    with os.fdopen(fd, "r") as f:
        return json.load(f)

def record(op, r):
    remove_if_exists(op, "receipt.tmp")
    private_file(op, "receipt.tmp", json.dumps(r).encode())
    os.replace("receipt.tmp", "receipt", src_dir_fd=op, dst_dir_fd=op)
    os.fsync(op)

def is_text(text):
    return re.search(r"[\x00-\x08\x0b\x0e-\x1f\x7f]", text) is None

def validate(text, rule):
    try:
        if rule == "JSON":
            def reject(value):
                raise ValueError("nonstandard constant")
            json.loads(text, parse_constant=reject)
        elif rule == "INI":
            configparser.ConfigParser(interpolation=None).read_string(text)
        elif rule != "NONE":
            stop("VALIDATION_FAILED")
    except (ValueError, configparser.Error, RecursionError):
        stop("VALIDATION_FAILED")

def move(source_fd, source, dest_fd, dest, exchange):
    # NOREPLACE for creation, EXCHANGE for replacement. A successful exchange also
    # keeps the original inode, content, ACL, ownership and mode as the local backup.
    fn = getattr(ctypes.CDLL(None, use_errno=True), "renameat2", None)
    if fn is None:
        stop("FAILED")
    if fn(source_fd, os.fsencode(source), dest_fd, os.fsencode(dest), 2 if exchange else 1):
        error = ctypes.get_errno()
        if error in (errno.EEXIST, errno.ENOENT, errno.ENOTDIR, errno.EISDIR):
            stop("CONFLICT")
        raise OSError(error, os.strerror(error))

def identity_matches(parent, name, identity):
    try:
        return snapshot(parent, name)["identity"] == identity
    except (Problem, OSError):
        return False

def apply_or_restore(parent, name, parts, op, r, restoring):
    # PREPARED/RESTORING are durable intents. A retry after a lost SSH reply can
    # recognize both sides of the completed rename without repeating the operation.
    old = r["after"] if restoring else r["before"]
    new = r["before"] if restoring else r["after"]
    expected = r["installedToken"] if restoring else r["expectedToken"]
    current = snapshot(parent, name)
    exchange = old is not None and new is not None
    if current["identity"] != new or not identity_matches(op, "stage", old):
        if current["identity"] != old or current["token"] != expected or not identity_matches(op, "stage", new):
            stop("CONFLICT")
        verify_parent(parts, parent)
        if new is None:
            move(parent, name, op, "stage", False)
        else:
            move(op, "stage", parent, name, exchange)
        # Non-cooperating writers can replace the name between inspection and
        # rename. An exchange keeps that entry; restore it if our stage is still there.
        if not identity_matches(op, "stage", old):
            if identity_matches(parent, name, new):
                if new is None:
                    move(op, "stage", parent, name, False)
                elif exchange:
                    move(op, "stage", parent, name, True)
                os.fsync(parent)
                os.fsync(op)
                stop("CONFLICT")
            stop("UNKNOWN")
    try:
        os.fsync(parent)
        os.fsync(op)
        verify_parent(parts, parent)
        current = snapshot(parent, name)
        if current["identity"] != new:
            stop("UNKNOWN")
        if restoring:
            r["phase"], r["restoredToken"] = "RESTORED", current["token"]
        else:
            r["phase"], r["installedToken"] = "APPLIED", current["token"]
        record(op, r)
        return {"status": r["phase"], "digest": current["digest"]}
    except (OSError, Problem):
        # The remote rename may have committed; keep its durable intent for recovery.
        stop("UNKNOWN")

def operate(q, parent, parts, op):
    name = parts[-1]
    r = receipt(op)
    restoring = q["action"] == "restore"
    if restoring:
        if not r or r["path"] != q["path"]:
            stop("CONFLICT")
        if r["phase"] == "RESTORED":
            current = snapshot(parent, name)
            if current["token"] != r["restoredToken"]:
                stop("CONFLICT")
            return {"status": "RESTORED", "digest": current["digest"]}
        if r["phase"] in ("PREPARED", "APPLIED"):
            current = snapshot(parent, name)
            if r["phase"] == "PREPARED":
                # Only accept a rename that demonstrably committed. A restore must
                # never publish a staged write that was interrupted before the rename.
                if current["identity"] != r["after"] or not identity_matches(op, "stage", r["before"]):
                    stop("CONFLICT")
                r["installedToken"] = current["token"]
            elif current["token"] != r["installedToken"]:
                stop("CONFLICT")
            r["phase"] = "RESTORING"
            record(op, r)
        return apply_or_restore(parent, name, parts, op, r, True)

    text = q["content"]
    raw = text.encode("utf-8")
    if len(raw) > LIMIT or not is_text(text):
        stop("VALIDATION_FAILED")
    new_digest = digest(raw)
    key = [q["path"], q["expected"]["state"], q["expected"]["token"], q["expected"]["digest"],
           new_digest, q["create"], q["validation"]]
    if r:
        if key != r["request"] or r["phase"] in ("RESTORING", "RESTORED"):
            stop("CONFLICT")
        if r["phase"] == "APPLIED":
            current = snapshot(parent, name)
            if current["token"] != r["installedToken"]:
                stop("CONFLICT")
            return {"status": "APPLIED", "digest": current["digest"]}
    else:
        current = snapshot(parent, name, attributes=True)
        if (current["state"], current["token"], current["digest"]) != tuple(key[1:4]):
            stop("CONFLICT")
        if current["state"] == "MISSING" and q["create"] is not True:
            stop("CONFLICT")
        validate(text, q["validation"])
        # A previous crash may have left an unpublished, unjournaled stage.
        remove_if_exists(op, "stage")
        private_file(op, "stage", raw, current)
        stage = snapshot(op, "stage")
        r = {"phase": "PREPARED", "request": key, "path": q["path"], "before": current["identity"],
             "after": stage["identity"], "expectedToken": current["token"]}
        record(op, r)
    return apply_or_restore(parent, name, parts, op, r, False)

def main(q):
    parts = external_path(q["path"])
    try:
        parent = parent_of(parts)
    except FileNotFoundError:
        stop("MISSING_PARENT" if q["action"] == "read" else "CONFLICT")
    try:
        if q["action"] == "read":
            v = snapshot(parent, parts[-1], content=q["includeContent"])
            verify_parent(parts, parent)
            v.pop("identity")
            return v
        if q["action"] not in ("apply", "restore") or not re.fullmatch(r"[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}", q["operationId"]):
            stop("FAILED")
        vault = private_dir(parent, VAULT, q["action"] == "apply")
        try:
            fcntl.flock(vault, fcntl.LOCK_EX)
            op = private_dir(vault, q["operationId"], q["action"] == "apply")
            try:
                return operate(q, parent, parts, op)
            finally:
                try:
                    # Validation/conflict before a durable intent has no backup to retain.
                    if receipt(op) is None:
                        remove_if_exists(op, "stage")
                        remove_if_exists(op, "receipt.tmp")
                        os.rmdir(q["operationId"], dir_fd=vault)
                finally:
                    os.close(op)
        finally:
            os.close(vault)
    finally:
        os.close(parent)

query = {}
try:
    query = json.loads(sys.stdin.buffer.readline(LIMIT * 8))
    reply = main(query)
except (Problem, OSError, ValueError, KeyError, TypeError) as e:
    code = str(e) if isinstance(e, Problem) else "ERROR"
    if isinstance(e, PermissionError):
        code = "DENIED"
    if isinstance(e, OSError) and e.errno in (errno.ENOTDIR, errno.ELOOP):
        code = "UNSAFE"
    if query.get("action") == "read":
        reply = {"state": code if code not in ("CONFLICT",) else "CHANGED", "digest": None, "token": None}
    else:
        if code in ("UNSAFE", "CHANGED", "TOO_LARGE", "UNSUPPORTED"):
            code = "CONFLICT"
        reply = {"status": code if code in ("CONFLICT", "VALIDATION_FAILED", "UNKNOWN") else "FAILED", "digest": None}
print(json.dumps(reply, ensure_ascii=True))
`;
