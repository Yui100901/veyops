import { shellQuote } from '../pipelines/pipeline.validation';

// Only Docker metadata leaves the host. Never walk a bind source or volume mountpoint.
export const inventoryScript = String.raw`
import json, os, re, subprocess, time
deadline=time.monotonic()+14
notes=set()
docker=['docker']
cli_env=dict(os.environ)
def read(args,cap=524288,overflow=None):
    left=deadline-time.monotonic()
    if left<0.1: raise TimeoutError()
    with subprocess.Popen(['timeout','-k','0.2',str(min(3,left))]+docker+args,env=cli_env,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL) as proc:
        data=proc.stdout.read(cap+1)
        if len(data)>cap:
            proc.stdout.close()
            if overflow:
                notes.add(overflow)
                return data.rsplit(b'\n',1)[0].decode().splitlines() if b'\n' in data else []
            raise ValueError('limit')
        if proc.wait()!=0: raise OSError('docker')
        return data.decode().splitlines()
def short(v,n=4096):
    if not isinstance(v,str) or not v or len(v)>n:return None
    return v
def fields(row):
    return [json.loads(x) for x in row.split('\t')]
fmt='\t'.join(['{{json .ID}}','{{json .Names}}','{{json .State}}','{{json .Mounts}}',
               '{{json (.Label "io.veyops.service")}}','{{json (.Label "com.docker.compose.project")}}','{{json (.Label "com.docker.compose.service")}}'])
# Resolve the same CLI context as the runtime list, then pin its local socket for this report.
endpoint=os.environ.get('DOCKER_HOST')
if os.environ.get('DOCKER_CONTEXT') or not endpoint:
    endpoint=read(['context','inspect','--format','{{.Endpoints.docker.Host}}'],4096)[0]
if not endpoint.startswith('unix:///'):raise ValueError('local Docker socket required')
cli_env.pop('DOCKER_CONTEXT',None)
cli_env.pop('DOCKER_HOST',None)
docker+=['--host',endpoint]
engine=read(['info','--format','{{.ID}}'],1024)[0]
containers={}; volumes={}; mounts_remaining=2048
def inspect_chunks(kind,items,fmt,accept):
    for start in range(0,len(items),16):
        batch=items[start:start+16]
        try:
            # The CLI may return successful lines and a non-zero status for a missing object.
            lines=read([kind,'inspect','--format',fmt,'--']+batch)
        except (OSError,ValueError,TimeoutError):
            lines=[]
            if len(batch)>1 and time.monotonic()<deadline-0.2:
                for item in batch:inspect_chunks(kind,[item],fmt,accept)
                continue
        for line in lines:
            try:accept(fields(line))
            except (ValueError,TypeError,KeyError,IndexError):notes.add('INSPECT_PARTIAL')
try:
    listing=read(['ps','-a','--no-trunc','--format',fmt],overflow='CONTAINER_LIMIT')
    if len(listing)>256: notes.add('CONTAINER_LIMIT')
    for line in listing[:256]:
        cid,name,state,hints,label,project,service=fields(line)
        if not re.fullmatch('[a-f0-9]{64}',cid) or not short(name,255):
            notes.add('CONTAINER_LIST');continue
        containers[cid]={'id':cid,'name':short(name,255),'state':short(state,32),'runtimeLabel':short(label,255),'composeProject':short(project,255),'composeService':short(service,255),'hints':short(hints,2048),'mounts':None}
except (ValueError,TypeError,OSError,TimeoutError):notes.add('CONTAINER_LIST')
def container_info(row):
    global mounts_remaining
    cid,mounts=row
    out=[]
    if mounts is not None and not isinstance(mounts,list):raise ValueError()
    for m in mounts or []:
        if not isinstance(m,dict):notes.add('INSPECT_PARTIAL');continue
        if not short(m.get('Type'),64) or (m.get('Type')=='volume' and not short(m.get('Name'),255)) or (m.get('Type')=='bind' and not short(m.get('Source'))):notes.add('INSPECT_PARTIAL')
        if mounts_remaining<=0:notes.add('MOUNT_LIMIT');break
        mounts_remaining-=1
        out.append({'type':short(m.get('Type'),64),'name':short(m.get('Name'),255),'source':short(m.get('Source')),'target':short(m.get('Destination')),'rw':m.get('RW') if isinstance(m.get('RW'),bool) else None})
    containers[cid]['mounts']=out
inspect_chunks('container',list(containers),'{{json .Id}}\t{{json .Mounts}}',container_info)
if any(c['mounts'] is None for c in containers.values()):notes.add('CONTAINER_INSPECT')
try:
    listed=read(['volume','ls','--format','{{json .Name}}'],overflow='VOLUME_LIMIT')
    if len(listed)>256:notes.add('VOLUME_LIMIT')
    for line in listed[:256]:
        name=short(json.loads(line),255)
        if name:volumes[name]={'name':name,'driver':None,'scope':None,'mountpoint':None}
except (ValueError,OSError,TimeoutError):notes.add('VOLUME_LIST')
def volume_info(row):
    name,driver,scope,path=row
    volumes[name]={'name':name,'driver':short(driver,255),'scope':short(scope,255),'mountpoint':short(path)}
inspect_chunks('volume',list(volumes),'{{json .Name}}\t{{json .Driver}}\t{{json .Scope}}\t{{json .Mountpoint}}',volume_info)
if any(not v['driver'] for v in volumes.values()):notes.add('VOLUME_INSPECT')
result={'engine':engine,'containers':list(containers.values()),'volumes':list(volumes.values()),'notes':sorted(notes)}
# Preserve complete rows if unusually long paths would exceed the transport budget.
while True:
    data=json.dumps(result,separators=(',',':'),ensure_ascii=False)
    if len(data.encode())<768*1024:break
    if result['containers']:result['containers'].pop()
    elif result['volumes']:result['volumes'].pop()
    else:raise ValueError()
    if 'OUTPUT_LIMIT' not in result['notes']:result['notes'].append('OUTPUT_LIMIT')
print(data)
`;
export const mountInventoryCommand = 'exec python3 -I -S -c ' + shellQuote(inventoryScript);
