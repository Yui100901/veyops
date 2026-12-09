import { shellQuote } from '../pipelines/pipeline.validation';

// Only fixed /proc fields are read. Command lines, environments and packet data are never requested.
export const incidentSampler = String.raw`
import os, sys, time, re, json, socket, subprocess, signal
signal.alarm(13)
if not sys.platform.startswith('linux'): raise SystemExit(1)
issues=set()
def limited(path, limit, note):
    with os.scandir(path) as items:
        for index,item in enumerate(items):
            if index>=limit:
                issues.add(note)
                break
            yield item.name

def processes():
    result={}
    for pid in limited('/proc', 8192, 'PROCESS_LIMIT'):
        if not pid.isdigit(): continue
        try:
            with open('/proc/'+pid+'/stat','rb') as f: stat=f.read(4096)
            end=stat.rindex(b')')
            fields=stat[end+2:].split()
            name=stat[stat.index(b'(')+1:end].decode('utf8','replace')
            result[(int(pid),int(fields[19]))]=(name,int(fields[11])+int(fields[12]),max(0,int(fields[21]))*page_size)
        except FileNotFoundError: pass
        except (OSError,ValueError,IndexError): issues.add('PROCESS_PARTIAL')
    return result

def rank(before, after, elapsed, hz):
    cpu=[]; rss=[]
    for key,(name,ticks,size) in after.items():
        row={'pid':key[0],'startTicks':key[1],'name':name}
        rss.append(dict(row,value=size))
        if key in before and ticks>=before[key][1]:
            cpu.append(dict(row,value=round(100*(ticks-before[key][1])/hz/elapsed,2)))
    return [sorted(rows,key=lambda x:(-x['value'],x['pid']))[:20] for rows in [cpu,rss]]

def decode_addr(raw):
    data=bytes.fromhex(raw)
    packed=b''.join(int.from_bytes(data[i:i+4],'big').to_bytes(4,sys.byteorder) for i in range(0,len(data),4))
    return socket.inet_ntop(socket.AF_INET if len(data)==4 else socket.AF_INET6,packed)

def listeners():
    rows=[]
    for proto in ['tcp','tcp6','udp','udp6']:
        try:
            with open('/proc/net/'+proto) as f:
                next(f,None)
                for index,line in enumerate(f):
                    if index>=4096 or len(rows)>=256:
                        issues.add('PORT_LIMIT');break
                    cols=line.split()
                    if proto.startswith('tcp') and cols[3]!='0A': continue
                    addr,port=cols[1].split(':')
                    if int(port,16)==0:continue
                    rows.append({'protocol':proto,'address':decode_addr(addr),'port':int(port,16),'inode':cols[9]})
        except (ValueError,IndexError,OSError): issues.add('PORT_PARTIAL')
    return rows

def same_process(pid,start):
    try:
        with open('/proc/%d/stat'%pid,'rb') as f: stat=f.read(4096)
        return int(stat[stat.rindex(b')')+2:].split()[19])==start
    except (OSError,ValueError,IndexError):return False

def identify(pid):
    try:
        with open('/proc/%d/cgroup'%pid) as f: data=f.read(4096)
        container=re.search(r'(?:^|/|docker-)([a-f0-9]{64})(?:\.scope)?(?:/|$)',data,re.M)
        if container:return container[1]
        unit=re.findall(r'/([\w@:.\\-]+\.service)(?:/|$)',data,re.M)
        return unit[-1][:180] if unit else None
    except OSError:return None

page_size=os.sysconf('SC_PAGE_SIZE')
first=time.monotonic();before=processes();time.sleep(0.45);second=time.monotonic();after=processes()
cpu,rss=rank(before,after,second-first,os.sysconf('SC_CLK_TCK'))
ports=listeners()
inodes={r['inode'] for r in ports};owners={};budget=32768
for (pid,start),(name,_,_) in after.items():
    if not inodes:break
    if time.monotonic()-first>7:issues.add('OWNER_LIMIT');break
    try:
        for fd in limited('/proc/%d/fd'%pid,1024,'OWNER_LIMIT'):
            budget-=1
            if budget<=0:break
            try: link=os.readlink('/proc/%d/fd/%s'%(pid,fd))
            except FileNotFoundError:continue
            if link.startswith('socket:[') and link[8:-1] in inodes:
                owners.setdefault(link[8:-1],{'pid':pid,'name':name,'startTicks':start})
    except FileNotFoundError:pass
    except OSError:issues.add('OWNER_PARTIAL')
    if budget<=0:issues.add('OWNER_LIMIT');break
for r in ports:
    owner=owners.get(r.pop('inode'))
    r['owner']=owner if owner and same_process(owner['pid'],owner['startTicks']) else None
for r in cpu+rss:
    runtime=identify(r['pid'])
    r['runtime']=runtime if same_process(r['pid'],r['startTicks']) else None
print(json.dumps({'intervalMs':round((second-first)*1000),'cpu':cpu,'rss':rss,'ports':ports,'docker':[],'notes':sorted(issues)}))
`;
export const incidentCommand = 'exec python3 -I -S -c ' + shellQuote(incidentSampler);
