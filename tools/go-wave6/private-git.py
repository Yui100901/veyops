"""Serve two authenticated smart-HTTP repositories only on the fixture target."""
import base64
import os
import subprocess
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit

root = Path('/fixture/git')
root.mkdir(mode=0o700)
tokens = {}
for name in ('frontend', 'api'):
    work = root / name
    subprocess.run(['git', 'init', '-q', '-b', 'main', str(work)], check=True)
    (work / 'version').write_text(name)
    (work / 'settings').mkdir()
    (work / 'settings' / 'release.env').write_text('CHANNEL=' + name + '\n')
    (work / 'empty.env').write_bytes(b'')
    (work / 'oversize.env').write_bytes(b'x' * 65537)
    (work / 'alias').symlink_to('settings')
    def git(*args):
        return subprocess.check_output(['git', '-C', str(work), '-c', 'user.name=fixture',
                                        '-c', 'user.email=ops@example.invalid', *args]).strip()
    git('add', '.')
    git('commit', '-qm', 'first')
    git('tag', '-a', 'v1', '-m', 'first')
    git('clone', '--bare', str(work), str(root / (name + '.git')))
    tokens[name] = 'Basic ' + base64.b64encode(('reader:' + name + '-fixture').encode()).decode()

class Git(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def serve_git(self):
        url = urlsplit(self.path)
        name = url.path.strip('/').split('/')[0].removesuffix('.git')
        if name not in tokens or self.headers.get('Authorization') != tokens[name]:
            self.send_response(401)
            self.send_header('WWW-Authenticate', 'Basic realm="fixture"')
            self.end_headers()
            return
        data = self.rfile.read(int(self.headers.get('Content-Length', 0)))
        env = dict(os.environ, GIT_PROJECT_ROOT=str(root), GIT_HTTP_EXPORT_ALL='1',
                   PATH_INFO=url.path, QUERY_STRING=url.query, REQUEST_METHOD=self.command,
                   CONTENT_TYPE=self.headers.get('Content-Type', ''), REMOTE_USER='reader')
        output = subprocess.check_output(['git', 'http-backend'], input=data, env=env)
        headers, body = output.split(b'\r\n\r\n', 1)
        self.send_response(200)
        for line in headers.decode().split('\r\n'):
            key, value = line.split(': ', 1)
            self.send_header(key, value)
        self.end_headers()
        self.wfile.write(body)
    do_GET = serve_git
    do_POST = serve_git

server = ThreadingHTTPServer(('127.0.0.1', 0), Git)
(root / 'port').write_text(str(server.server_port))
server.serve_forever()
