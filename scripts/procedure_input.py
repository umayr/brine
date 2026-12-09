"""Read one operator-selected stack name without forwarding credentials or API objects."""
import http.client
import json
import os
import re
import stat


def inventory(port, file, stack):
    if not 1 <= port <= 65535 or not re.fullmatch('[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}', stack):
        raise ValueError('invalid inventory grant')
    fd = os.open(file, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, 'rb') as f:
        mode = os.fstat(fd)
        if not stat.S_ISREG(mode.st_mode) or mode.st_uid != os.getuid() or mode.st_mode & 0o077:
            raise ValueError('private owned scoped-key file required')
        token = f.read(50)
    if not re.fullmatch(rb'brk1_[a-zA-Z0-9_-]{43}\n?', token):
        raise ValueError('invalid scoped key file')
    # Literal loopback only. No proxies, redirects, cookies, alternate routes or guest parameters.
    conn = http.client.HTTPConnection('127.0.0.1', port, timeout=2)
    try:
        conn.request('GET', '/api/stacks', headers={'Authorization': 'Bearer '+token.strip().decode('ascii')})
        response = conn.getresponse()
        if response.status != 200: raise ValueError('inventory grant denied')
        raw = response.read(65537)
        if len(raw)>65536: raise ValueError('inventory exceeds input budget')
        rows=json.loads(raw)
        if not isinstance(rows,list) or sum(isinstance(row,dict) and row.get('name')==stack for row in rows)!=1:
            raise ValueError('stack input unavailable')
    except (http.client.HTTPException,OSError,UnicodeError,RecursionError,json.JSONDecodeError):
        raise ValueError('inventory unavailable') from None
    finally: conn.close()
    return {'version':1,'stack':stack}
