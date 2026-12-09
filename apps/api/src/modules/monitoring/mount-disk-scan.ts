// The helper accepts only server-side catalog paths. No file contents or Docker credentials are returned.
export const mountDiskScan = String.raw`
import http.client, json, os, re, signal, socket, stat, sys, time

def mounts():
    result = {}
    with open("/proc/self/mountinfo", encoding="utf-8", errors="replace") as f:
        for line in f:
            left, right = line.rstrip().split(" - ", 1)
            fields = left.split()
            mount = re.sub(r"\\([0-7]{3})", lambda m: chr(int(m.group(1),8)), fields[4])
            result[mount] = (fields[0], fields[2], right.split()[0])
    return result

class DockerConnection(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(min(1.5, max(.1, deadline-time.monotonic())))
        self.sock.connect("/var/run/docker.sock")

def docker_get(path):
    if time.monotonic() >= deadline: raise TimeoutError()
    conn = DockerConnection("localhost")
    try:
        conn.request("GET",path)
        resp=conn.getresponse()
        if resp.status!=200: raise ValueError()
        data=resp.read(2097153)
        if len(data)>2097152: raise ValueError()
        return json.loads(data)
    finally:
        conn.close()

def on_mount(path):
    # Include bind mounts on the same device as distinct mount points.
    for parent in (path, *parents(path)):
        if parent in table: return parent == mount
    return False

def parents(path):
    while path != "/":
        path=os.path.dirname(path)
        yield path

def layer_sources():
    if not os.path.exists("/var/run/docker.sock"):
        if q["registeredImages"]:
            notes.add("已登记 Docker 镜像，当前无法读取本机 Docker 引擎")
        return
    try:
        info=docker_get("/info")
        root=info["DockerRootDir"]
        if not valid_path(root) or os.path.realpath(root)!=root:
            raise ValueError()
        driver=info.get("Driver")
        records=docker_get("/images/json?all=1")
        if not isinstance(records,list): raise ValueError()
        if not records: return
        # Other storage backends (especially containerd) may store images outside DockerRootDir.
        # Only report logical sizes on the selected mount when the storage location is established.
        if driver != "overlay2":
            notes.add("当前 Docker 存储驱动缺少可核实的镜像层挂载位置")
            return
        store=os.path.join(root,"overlay2")
        store_here=on_mount(store)
        candidates={}
        complete=len(records)<=64
        if not complete: notes.add("镜像清单超过本次核对上限")
        for entry in records[:64]:
            image=entry.get("Id","")
            if not re.fullmatch(r"sha256:[a-f0-9]{64}",image):
                complete=False
                notes.add("镜像清单含无法辨认的实例")
                continue
            if image in candidates: continue
            tags=entry.get("RepoTags") or []
            logical=entry.get("Size")
            summary={"id":image,"tags":[t[:256] for t in tags[:12] if isinstance(t,str)],"logical":logical if isinstance(logical,int) and logical>=0 else None}
            candidates[image]=summary
            try:
                detail=docker_get("/images/"+image+"/json")
                if detail.get("Id")!=image or detail["GraphDriver"]["Name"]!="overlay2": raise ValueError()
                data=detail["GraphDriver"]["Data"]
                paths=([data["UpperDir"]] if data.get("UpperDir") else [])+(data["LowerDir"].split(":") if data.get("LowerDir") else [])
                if not paths or len(paths)>128: raise ValueError()
                local_layers=set()
                for path in paths:
                    path=os.path.realpath(path)
                    # Only layer diff directories directly under the engine's overlay2 store.
                    if not re.fullmatch(re.escape(store)+r"/[a-zA-Z0-9_-]+/diff",path): raise ValueError()
                    if on_mount(path):
                        local_layers.add(path)
                if local_layers: images.append(summary)
                for path in local_layers: layer_owners.setdefault(path,set()).add(image)
            except (OSError,ValueError,KeyError,TypeError,http.client.HTTPException):
                complete=False
                if store_here:
                    images.append(summary)
                notes.add("部分镜像层的位置或大小无法核实")
        return complete
    except (OSError,ValueError,KeyError,TypeError,http.client.HTTPException):
        notes.add("Docker 引擎不可读或检查超时")

def valid_path(path):
    return isinstance(path,str) and path.startswith("/") and path!="/" and os.path.normpath(path)==path and not any(ord(c)<32 for c in path)

def open_parent(path):
    flags=os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW
    parts=path.strip("/").split("/")
    fd=os.open("/",flags)
    try:
        for part in parts[:-1]:
            child=os.open(part,flags,dir_fd=fd)
            os.close(fd); fd=child
        return fd,parts[-1]
    except BaseException:
        os.close(fd); raise

class Exhausted(Exception):
    pass

def walk(fd, name, path, counter, depth=0):
    global entries
    entries+=1
    if entries>50000 or depth>100 or time.monotonic()>=deadline: raise Exhausted()
    # Nested registrations have their own result; an ancestor's bytes exclude them.
    if depth and (path in roots or path in table): return
    try:
        s=os.stat(name,dir_fd=fd,follow_symlinks=False)
        if s.st_dev!=device: return
        if not depth and stat.S_ISLNK(s.st_mode):
            counter["ok"]=False; return
        identity=(s.st_dev,s.st_ino)
        if identity in visited: return
        visited.add(identity)
        counter["bytes"] += s.st_blocks*512
        if depth==0:
            counter["single"]=stat.S_ISREG(s.st_mode) and s.st_nlink==1 and fstype in ("ext2","ext3","ext4","tmpfs")
            counter["size"]=s.st_size
        if not stat.S_ISDIR(s.st_mode): return
        directory=os.open(name,os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW,dir_fd=fd)
        try:
            opened=os.fstat(directory)
            if (opened.st_dev,opened.st_ino)!=identity:
                counter["ok"]=False; return
            with os.scandir(directory) as items:
                for item in items: walk(directory,item.name,os.path.join(path,item.name),counter,depth+1)
        finally: os.close(directory)
    except (OSError,ValueError):
        counter["ok"]=False

q=json.loads(sys.argv[1]); mount=q["mount"]; deadline=time.monotonic()+10
notes=set(); table=mounts(); images=[]; layer_owners={}; visited=set(); entries=0
if (not mount in table or table[mount][:2]!=(q["id"],q["device"]) or
        (q.get("boot") and open("/proc/sys/kernel/random/boot_id").read().strip()!=q["boot"])):
    print('{"changed":true}'); sys.exit()
fstype=table[mount][2]
device=os.stat(mount).st_dev
fs=os.statvfs(mount); used=(fs.f_blocks-fs.f_bfree)*fs.f_frsize
roots={p:{"key":i} for i,p in enumerate(q["paths"]) if valid_path(p) and on_mount(p) and p!=mount}
# A signal deadline must escape the per-image network error handler.
class DockerBudgetExpired(Exception):
    pass

def expired(signum, frame):
    raise DockerBudgetExpired()
signal.signal(signal.SIGALRM,expired)
signal.setitimer(signal.ITIMER_REAL,3)
inventory_complete=False
try:
    inventory_complete=layer_sources()
except DockerBudgetExpired:
    notes.add("Docker 引擎检查达到时限")
finally:
    signal.setitimer(signal.ITIMER_REAL,0)
for p, owners in layer_owners.items():
    if p==mount:
        notes.add("镜像层占用整个挂载点，已跳过遍历"); continue
    if p in roots:
        notes.add("登记路径与 Docker 层重复，已归入登记路径"); continue
    if len(owners)==1 and not inventory_complete:
        notes.add("镜像清单不完整，无法确认独占的镜像层已计入未归因部分")
        roots[p]=None
    else:
        roots[p]={"image":next(iter(owners)) if len(owners)==1 else "*"}
rows=[]
exhausted=False
for p,desc in sorted(roots.items(),key=lambda item: (-len(item[0]),item[0])):
    if desc is None: continue
    counter={"bytes":0,"ok":True,"single":False,"size":0}
    try:
        if exhausted or time.monotonic()>=deadline: raise Exhausted()
        fd,name=open_parent(p)
        try: walk(fd,name,p,counter)
        finally: os.close(fd)
    except Exhausted:
        exhausted=True
        counter["ok"]=False
        notes.add("达到本次扫描的时间或条目上限")
    except (OSError,ValueError):
        counter["ok"]=False
    if not counter["ok"]: notes.add("部分登记对象已失效、不可读取或未扫描完整")
    rows.append({**desc,**counter})
if mounts().get(mount)!=table[mount]:
    print('{"changed":true}'); sys.exit()
print(json.dumps({"used":used,"possibleReflinks":fstype not in ("ext2","ext3","ext4","tmpfs","squashfs"),"rows":rows,"images":images,"notes":sorted(notes)},ensure_ascii=True))
`;
