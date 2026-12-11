// Fixed Linux helper. The SSH environment carries the private JSON request on stdin.
// Only a small structured status is returned. PostgreSQL diagnostics can contain data.
export const postgresProtectionAgent = String.raw`
import hashlib, json, os, re, signal, stat, subprocess, sys

os.umask(0o077)
q = json.loads(os.environ.pop("VEYOPS_PG_REQUEST"))
TIMEOUT = 1800
ID = re.compile(r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}")
PRIVATE = ".veyops-postgres"
DIRECTORY = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW

class Failure(Exception):
    pass

def fail(code):
    raise Failure(code)

def host_id():
    with open("/etc/machine-id", encoding="ascii") as f:
        machine = f.read(128).strip()
    if not re.fullmatch(r"[0-9a-f]{32}", machine) or machine == "0" * 32:
        fail("ISOLATION_FAILED")
    return hashlib.sha256(machine.encode()).hexdigest()

def directory(path):
    if not isinstance(path, str) or not path.startswith("/") or path == "/":
        fail("STORAGE_FAILED")
    fd = os.open("/", DIRECTORY)
    try:
        for part in path[1:].split("/"):
            if part in ("", ".", ".."):
                fail("STORAGE_FAILED")
            child = os.open(part, DIRECTORY, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd
    except BaseException:
        os.close(fd)
        raise

def private(fd):
    st = os.fstat(fd)
    if st.st_uid != os.geteuid() or stat.S_IMODE(st.st_mode) != 0o700:
        fail("STORAGE_FAILED")
    return fd

def vault(create):
    base = directory(q["directory"])
    try:
        if create:
            try:
                os.mkdir(PRIVATE, 0o700, dir_fd=base)
                os.fsync(base)
            except FileExistsError:
                pass
        return private(os.open(PRIVATE, DIRECTORY, dir_fd=base))
    finally:
        os.close(base)

def read_digest(parent, name, durable=False):
    fd = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=parent)
    with os.fdopen(fd, "rb") as f:
        before = os.fstat(fd)
        if not stat.S_ISREG(before.st_mode) or before.st_uid != os.geteuid() or stat.S_IMODE(before.st_mode) & 0o077:
            fail("INTEGRITY_FAILED")
        sha = hashlib.sha256()
        for block in iter(lambda: f.read(1024*1024), b""):
            sha.update(block)
        if durable:
            os.fsync(fd)
        after = os.stat(name, dir_fd=parent, follow_symlinks=False)
        if (before.st_dev,before.st_ino,before.st_size,before.st_mtime_ns) != (after.st_dev,after.st_ino,after.st_size,after.st_mtime_ns):
            fail("INTEGRITY_FAILED")
        return {"sha256":sha.hexdigest(), "size":before.st_size}

def matches(result):
    if result["sha256"] != q["sha256"] or result["size"] != q["size"]:
        fail("INTEGRITY_FAILED")

def pg_env(db, readonly):
    opt = "-c search_path=pg_catalog"
    if readonly:
        opt += " -c default_transaction_read_only=on"
    return {"PATH":os.environ.get("PATH","/usr/bin:/bin"), "LC_ALL":"C", "PGHOST":"127.0.0.1",
            "PGPORT":str(q["port"]), "PGDATABASE":db, "PGUSER":q["username"], "PGPASSWORD":q["password"],
            "PGCONNECT_TIMEOUT":"10", "PGAPPNAME":"veyops-service-protection", "PGOPTIONS":opt}

def tool(args, db, readonly=False, text=None):
    # Ignore any user rc and libpq connection overrides inherited from SSH.
    return subprocess.run(args, input=text, text=True, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                          env=pg_env(db, readonly), timeout=TIMEOUT, check=True).stdout.strip()

def sql(db, statement, readonly=True):
    return tool(["psql","-X","-w","-qAt","-v","ON_ERROR_STOP=1","-f","-"], db, readonly, statement)

def cluster(db):
    system = sql(db, "SELECT system_identifier::text FROM pg_catalog.pg_control_system();")
    if not re.fullmatch(r"[0-9]{1,20}", system):
        fail("ISOLATION_FAILED")
    return system

def compatible_tool(db, name, archive_major=0):
    try:
        server_major = int(sql(db, "SHOW server_version_num;")) // 10000
        version = tool([name, "--version"], db)
        match = re.search(r"\(PostgreSQL\)\s+(\d+)\.", version)
        if not match or int(match.group(1)) != server_major or server_major < archive_major:
            fail("TOOL_VERSION_MISMATCH")
        return server_major
    except (ValueError, OSError, subprocess.SubprocessError):
        fail("TOOL_VERSION_MISMATCH")

def ident(s):
    if not isinstance(s, str) or not s or len(s.encode()) > 63 or "\0" in s:
        fail("CHECK_FAILED")
    return '"' + s.replace('"','""') + '"'

def literal(s):
    return "pg_catalog.convert_from(pg_catalog.decode('" + s.encode("utf8").hex() + "','hex'),'UTF8')"

def verify_marker(name, check):
    if not check:
        return sql(name, "SELECT 1;") == "1"
    rel = ident(check["schema"]) + "." + ident(check["table"])
    if check.get("column"):
        return sql(name, "SELECT EXISTS (SELECT 1 FROM " + rel + " WHERE " + ident(check["column"]) +
                   "::pg_catalog.text = " + literal(check["value"]) + ");") == "t"
    return sql(name, "SELECT 1 FROM " + rel + " LIMIT 0; SELECT 1;") == "1"

def restore(path):
    admin = q["database"]
    try:
        system = cluster(admin)
        if system in (q["sourceSystemId"], q["currentSourceSystemId"]):
            fail("ISOLATION_FAILED")
        # A dump can contain executable database objects. Use a dedicated CREATEDB
        # role in the verification cluster, never a PostgreSQL/operating-system administrator.
        safe = sql(admin, """SELECT rolcreatedb AND NOT rolsuper AND NOT rolcreaterole
           AND NOT rolreplication AND NOT rolbypassrls
           AND NOT pg_has_role(current_user,'pg_execute_server_program','MEMBER')
           AND NOT pg_has_role(current_user,'pg_write_server_files','MEMBER')
           AND NOT pg_has_role(current_user,'pg_read_server_files','MEMBER')
           FROM pg_catalog.pg_roles WHERE rolname = current_user;""")
        if safe != "t":
            fail("ISOLATION_FAILED")
    except subprocess.SubprocessError:
        fail("ISOLATION_FAILED")
    restore_major = compatible_tool(admin, "pg_restore", q.get("dumpMajor", 0))
    name = "veyops_verify_" + q["stageId"].replace("-","")
    ident_name = ident(name)
    # Never reuse or truncate an existing database. Only clean up a database this
    # invocation actually created. Recheck its OID and cluster before DROP.
    sql(admin, "CREATE DATABASE " + ident_name + " TEMPLATE template0;", False)
    oid = None
    try:
        oid_sql = "SELECT oid FROM pg_catalog.pg_database WHERE datname = " + literal(name) + ";"
        oid = sql(admin, oid_sql)
        if not oid.isdigit():
            fail("RESTORE_FAILED")
        sql(admin, "REVOKE CONNECT ON DATABASE " + ident_name + " FROM PUBLIC;", False)
        tool(["pg_restore","--no-password","--single-transaction","--exit-on-error","--no-owner",
              "--no-privileges","--no-tablespaces","--no-subscriptions","--no-publications","--dbname",name,path], name)
        try:
            if not verify_marker(name, q.get("check")):
                fail("CHECK_FAILED")
        except subprocess.SubprocessError:
            fail("CHECK_FAILED")
        return {"database":name,"systemId":system,"restoreMajor":restore_major}
    finally:
        try:
            if not oid or cluster(admin) != system or sql(admin, oid_sql) != oid:
                fail("CLEANUP_FAILED")
            sql(admin, "DROP DATABASE " + ident_name + ";", False)
        except (OSError, subprocess.SubprocessError):
            fail("CLEANUP_FAILED")

def main():
    action = q["action"]
    machine = host_id()
    if action == "identity":
        return {"hostId":machine}
    if machine != q["hostId"]:
        fail("ISOLATION_FAILED")
    if action == "cluster":
        return {"systemId":cluster(q["database"])}
    stage_id = q.get("stageId","")
    if stage_id and not ID.fullmatch(stage_id):
        fail("STORAGE_FAILED")
    vault_action = "directory" in q
    fd = vault(action == "stage") if vault_action else directory("/tmp")
    path = q["directory"] + "/" + PRIVATE if vault_action else "/tmp"
    stage = "veyops-pg-" + stage_id
    file = q.get("id","")
    if file and not ID.fullmatch(file):
        fail("STORAGE_FAILED")
    file += ".dump"
    try:
        if action == "stage":
            os.mkdir(stage, 0o700, dir_fd=fd)
            return {"stage":path + "/" + stage + "/archive"}
        if action in ("inspect","remove"):
            try:
                matches(read_digest(fd, file))
            except FileNotFoundError:
                if action == "remove":
                    return {}
                fail("INTEGRITY_FAILED")
            if action == "remove":
                os.unlink(file, dir_fd=fd)
                os.fsync(fd)
            return {}
        stagefd = private(os.open(stage, DIRECTORY, dir_fd=fd))
        stagepath = path + "/" + stage + "/archive"
        try:
            if action == "cleanup":
                try:
                    os.unlink("archive", dir_fd=stagefd)
                except FileNotFoundError:
                    pass
                os.rmdir(stage, dir_fd=fd)
                return {}
            if action == "dump":
                system = cluster(q["database"])
                dump_major = compatible_tool(q["database"], "pg_dump")
                tool(["pg_dump","--no-password","--format=custom","--file",stagepath],q["database"],True)
                if cluster(q["database"]) != system:
                    fail("ISOLATION_FAILED")
                return dict(read_digest(stagefd, "archive"), sourceSystemId=system, dumpMajor=dump_major)
            if action == "publish":
                matches(read_digest(stagefd,"archive",True))
                try:
                    os.link("archive",file,src_dir_fd=stagefd,dst_dir_fd=fd,follow_symlinks=False)
                except FileExistsError:
                    matches(read_digest(fd,file))
                os.fsync(fd)
                return {}
            if action == "restore":
                matches(read_digest(stagefd,"archive"))
                return restore(stagepath)
            fail("STORAGE_FAILED")
        finally:
            os.close(stagefd)
    finally:
        os.close(fd)

try:
    result = main()
    print(json.dumps({"ok":True, "result":result}))
except Failure as e:
    print(json.dumps({"ok":False,"code":str(e)}))
except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError):
    print(json.dumps({"ok":False}))
`;
