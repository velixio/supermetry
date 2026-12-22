"""Release server for the tests of install.sh and install.ps1.

Usage: install-test-server.py ARCHIVE PORTS LOG

It serves ARCHIVE under any name and a matching SHA256SUMS. The last word of the
first path element says what goes wrong: /curl-busy/supermetry_1.2.3_linux_amd64.tar.gz
"""
import hashlib
import http.server
import socket
import sys
import threading
import time

archive_path, ports_path, log_path = sys.argv[1:]
with open(archive_path, 'rb') as file:
    archive = file.read()
seen, names, lock = {}, {}, threading.Lock()


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        with lock:
            seen[self.path] = count = seen.get(self.path, 0) + 1
            with open(log_path, 'a') as log:
                print(self.command, self.path, file=log)
        if self.path.endswith('/latest'):
            if 'silent' in self.path and count == 1:
                time.sleep(60)
                return
            self.send_response(302)
            self.send_header('Location', '/releases/tag/v1.2.3')
            self.end_headers()
            return
        run, _, name = self.path.strip('/').partition('/')
        mode = run.rpartition('-')[2]
        body = archive
        if name == 'SHA256SUMS':
            digest = hashlib.sha256(archive if mode != 'badsum' else b'other').hexdigest()
            body = f'{digest}  {names.get(run)}\n'.encode()
        else:
            names[run] = name
        if mode == 'missing' or mode == 'busy' and count == 1:
            self.send_error(404 if mode == 'missing' else 503)
            return
        if mode == 'dead' or mode == 'silent' and count == 1:
            time.sleep(60)
            return
        self.send_response(200)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        if self.command == 'HEAD':
            return
        if mode in ('halfway', 'short') and count == 1:
            self.wfile.write(body[:20])
            self.wfile.flush()
            if mode == 'halfway':
                time.sleep(60)
            return
        self.wfile.write(body)

    do_HEAD = do_GET

    def log_message(self, *args):
        pass


server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
server.daemon_threads = True
# A full backlog drops new connections, like a network that swallows packets.
# On Windows it refuses them instead.
full = socket.socket()
full.bind(('127.0.0.1', 0))
full.listen(0)
held = []
for _ in range(4):
    client = socket.socket()
    client.setblocking(False)
    client.connect_ex(full.getsockname())
    held.append(client)
time.sleep(0.2)
with open(ports_path, 'w') as ports:
    print(server.server_port, full.getsockname()[1], file=ports)
server.serve_forever()
