"""A small keep-alive HTTP client over http.client."""

import http.client
import json
import urllib.parse

from fw.dataset import mapping as mp
from fw.dataset.errors import Failure


class Client:
    def __init__(self, base_url, timeout=30):
        u = urllib.parse.urlsplit(base_url)
        self.host, self.port = u.hostname, u.port or 80
        self.timeout = timeout
        self.conn = None

    def request(self, method, path, body=None, cookie=None):
        """One request. Returns (status, body bytes, header list). One retry on a closed connection."""
        headers = {}
        data = None
        if body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        if cookie:
            headers["Cookie"] = cookie
        for attempt in (0, 1):
            if self.conn is None:
                self.conn = http.client.HTTPConnection(self.host, self.port, timeout=self.timeout)
            try:
                self.conn.request(method, path, body=data, headers=headers)
                r = self.conn.getresponse()
                return r.status, r.read(), r.getheaders()
            except (http.client.HTTPException, OSError) as e:
                self.close()
                if attempt:
                    raise Failure(f"{method} {path} failed: {e}", "start the app and check the base URL") from None

    def close(self):
        if self.conn is not None:
            self.conn.close()
            self.conn = None


def session_cookie(headers, name):
    """The `name=value` pair of the Set-Cookie header with this cookie name, or None."""
    for k, v in headers:
        if k.lower() == "set-cookie":
            pair = v.split(";", 1)[0].strip()
            if pair.split("=", 1)[0] == name:
                return pair
    return None


def sign(client, m, which, n):
    """Runs the sign-up or the sign-in of user n. Returns (user id or None, cookie or None, status, body)."""
    spec = m[which]
    values = {"email": mp.email(m, n), "password": m["password"], "n": n}
    status, body, headers = client.request(spec["method"], spec["path"], mp.render_body(spec["body"], values))
    cookie = session_cookie(headers, m["cookie_name"])
    uid = None
    if status in spec["ok_status"]:
        try:
            uid = mp.json_path(json.loads(body), m["signin"]["user_id_path"])
        except ValueError:
            uid = None
    return uid, cookie, status, body
