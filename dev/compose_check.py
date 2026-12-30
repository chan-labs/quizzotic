#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Starts deploy/docker-compose.yaml with throwaway values and checks images end
to end, including that an export restores them into an empty instance. CI runs it (the "compose example" job). It needs Docker, ports 80 and
443, and QUIZZOTIC_IMAGE / QUIZZOTIC_TAG naming the image to run. It runs as its
own compose project with its values in the environment, so it ignores
deploy/.env, leaves a running example's volumes alone, and removes its stack and
volumes when it ends.

Sign-in goes through the real Pocket ID over HTTPS. Its setup and one-time login
APIs stand in for passkeys, and this script takes the place of the browser. The
.internal host names get certificates from Caddy's own authority, which the
script and, through an extra compose file, Quizzotic are told to trust.
"""

import base64
import hashlib
import http.client
import io
import json
import os
import re
import secrets
import socket
import ssl
import struct
import subprocess
import sys
import tempfile
import time
import urllib.parse
import zipfile
import zlib

DEPLOY = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "deploy")
QUIZ, IDP = "quizzotic.internal", "auth.internal"
PACK_IMAGES = 17
TMP = tempfile.mkdtemp(prefix="quizzotic-compose-")
VALUES = {}  # what deploy/.env would set, given to compose in its environment
CA = os.path.join(TMP, "ca.crt")
FILES = ["docker-compose.yaml"]  # grows with the files the run adds


def compose(*args, files=(), check=True, **io_args):
    cmd = ["docker", "compose", "-p", "quizzotic-check", "--env-file", os.devnull]
    for f in (*FILES, *files):
        cmd += ["-f", f]
    print("$ docker compose", " ".join(args), flush=True)
    return subprocess.run(cmd + list(args), cwd=DEPLOY, env={**os.environ, **VALUES}, check=check, timeout=300,
                          **io_args)


class HTTPS(http.client.HTTPSConnection):
    """HTTPS to a host name that is served on 127.0.0.1."""

    def connect(self):
        raw = socket.create_connection(("127.0.0.1", 443), self.timeout)
        context = ssl.create_default_context(cafile=CA)
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        self.sock = context.wrap_socket(raw, server_hostname=self.host)


class Browser:
    """Cookies per host and no redirects followed."""

    def __init__(self):
        self.jar = {}

    def request(self, host, method, path, body=None, headers=None, form=None, data=None):
        headers = dict(headers or {})
        if form is not None:
            body = urllib.parse.urlencode(form).encode()
            headers["Content-Type"] = "application/x-www-form-urlencoded"
        if data is not None:
            body = json.dumps(data).encode()
            headers["Content-Type"] = "application/json"
        headers.setdefault("Origin", "https://" + host)
        if self.jar.get(host):
            headers["Cookie"] = "; ".join(f"{k}={v}" for k, v in self.jar[host].items())
        conn = HTTPS(host, timeout=60)
        conn.request(method, path, body, headers)
        res = conn.getresponse()
        out = res.read()
        for name, value in res.getheaders():
            if name.lower() == "set-cookie":
                k, _, v = value.split(";", 1)[0].partition("=")
                self.jar.setdefault(host, {})[k] = v
        conn.close()
        return res.status, res.headers, out


def expect(res, *statuses, what):
    status, headers, body = res
    if status not in statuses:
        raise AssertionError(f"{what}: status {status}, want {statuses}: {body[:500]!r}")
    return headers, body


def ok(msg):
    print("PASS:", msg, flush=True)


def pkce():
    verifier = secrets.token_urlsafe(48)
    digest = hashlib.sha256(verifier.encode()).digest()
    return verifier, base64.urlsafe_b64encode(digest).rstrip(b"=").decode()


def wait_healthz():
    deadline = time.time() + 90
    while True:
        try:
            if Browser().request(QUIZ, "GET", "/healthz")[0] == 200:
                return
        except OSError:
            pass
        if time.time() > deadline:
            raise AssertionError("quizzotic did not come back")
        time.sleep(1)


def wait_idp():
    deadline = time.time() + 60
    while True:
        try:
            if Browser().request(IDP, "GET", "/.well-known/openid-configuration")[0] == 200:
                return
        except OSError:
            pass
        if time.time() > deadline:
            raise AssertionError("pocket-id is not reachable over HTTPS")
        time.sleep(1)


def set_up_pocket_id(admin):
    """Creates the first admin and the two clients; returns the web secret."""
    expect(admin.request(IDP, "POST", "/api/signup/setup", data={
        "username": "owner", "firstName": "Owner", "email": "owner@example.com"}), 200, what="pocket-id setup")
    for client, public, callback in (
            ("quizzotic-web", False, f"https://{QUIZ}/auth/callback"),
            ("quizzotic-agent", True, "http://127.0.0.1/callback")):
        expect(admin.request(IDP, "POST", "/api/oidc/clients", data={
            "id": client, "name": client, "callbackURLs": [callback],
            "isPublic": public, "pkceEnabled": True}), 200, 201, what="create " + client)
    _, body = expect(admin.request(IDP, "POST", "/api/oidc/clients/quizzotic-web/secret"), 200, what="client secret")
    return json.loads(body)["secret"]


def second_user(admin):
    _, body = expect(admin.request(IDP, "POST", "/api/users", data={
        "username": "other", "firstName": "Other", "displayName": "Other",
        "email": "other@example.com"}), 200, 201, what="create user")
    uid = json.loads(body)["id"]
    _, body = expect(admin.request(IDP, "POST", f"/api/users/{uid}/one-time-access-token",
                                   data={"userId": uid, "ttl": "1h"}), 200, 201, what="one-time token")
    user = Browser()
    expect(user.request(IDP, "POST", "/api/one-time-access-token/" + json.loads(body)["token"]),
           200, what="one-time sign-in")
    return user


def authorize(user, query):
    """What Pocket ID's consent page does; returns the code and issuer."""
    _, body = expect(user.request(IDP, "POST", "/api/oidc/authorize", data={
        "clientID": query["client_id"], "scope": query["scope"], "callbackURL": query["redirect_uri"],
        "nonce": query.get("nonce", ""), "codeChallenge": query["code_challenge"],
        "codeChallengeMethod": "S256"}), 200, what="authorize")
    return json.loads(body)


def web_sign_in(user):
    headers, _ = expect(user.request(QUIZ, "GET", "/auth/login"), 302, 303, what="/auth/login")
    query = dict(urllib.parse.parse_qsl(urllib.parse.urlsplit(headers["Location"]).query))
    granted = authorize(user, query)
    back = {"code": granted["code"], "state": query["state"]}
    if granted.get("issuer"):
        back["iss"] = granted["issuer"]
    expect(user.request(QUIZ, "GET", "/auth/callback?" + urllib.parse.urlencode(back)), 302, 303, what="callback")
    expect(user.request(QUIZ, "GET", "/api/v1/me"), 200, what="/me")


def agent_token(user):
    verifier, challenge = pkce()
    redirect = "http://127.0.0.1/callback"
    granted = authorize(user, {"client_id": "quizzotic-agent", "scope": "openid profile email",
                               "redirect_uri": redirect, "code_challenge": challenge})
    _, body = expect(user.request(IDP, "POST", "/api/oidc/token", form={
        "grant_type": "authorization_code", "code": granted["code"], "client_id": "quizzotic-agent",
        "redirect_uri": redirect, "code_verifier": verifier}), 200, what="agent token")
    return json.loads(body)["access_token"]


def mcp_call(token, tool, arguments):
    _, body = expect(Browser().request(QUIZ, "POST", "/mcp", data={
        "jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": tool, "arguments": arguments}},
        headers={"Authorization": "Bearer " + token, "Accept": "application/json, text/event-stream"}),
        200, what="mcp " + tool)
    text = body.decode()
    if text.startswith(("event:", "data:")):
        text = next(line[5:] for line in text.splitlines() if line.startswith("data:"))
    result = json.loads(text)["result"]
    if result.get("isError"):
        raise AssertionError(f"mcp {tool}: {result}")
    return json.loads(result["content"][0]["text"])


def png(shade):
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    pixels = b"".join(b"\x00" + bytes([shade]) * 8 for _ in range(8))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 8, 8, 8, 0, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(pixels)) + chunk(b"IEND", b""))


def pictures(user):
    """Every image the user owns, as {id: sha256 of the served file}."""
    _, body = expect(user.request(QUIZ, "GET", "/api/v1/images?limit=100"), 200, what="list images")
    out = {}
    for img in json.loads(body)["items"]:
        headers, data = expect(user.request(QUIZ, "GET", f"/api/v1/images/{img['id']}/content"),
                               200, what="content")
        assert len(data) == img["bytes"] and headers["Content-Type"] == img["media_type"], img
        out[img["id"]] = hashlib.sha256(data).hexdigest()
    return out


def user_id(user):
    _, body = expect(user.request(QUIZ, "GET", "/api/v1/me"), 200, what="/me")
    return json.loads(body)["user"]["id"]


def listing(user, path, **query):
    """Every item of a paged list."""
    out, query = [], {"limit": 100, **query}
    while True:
        _, body = expect(user.request(QUIZ, "GET", path + "?" + urllib.parse.urlencode(query)), 200, what=path)
        page = json.loads(body)
        out += page["items"]
        if not page["next_cursor"]:
            return out
        query["cursor"] = page["next_cursor"]


def library(user):
    """Every problem the user owns, with its answers and status, and which
    problems each tag is on."""
    problems = {p["id"]: p for p in listing(user, "/api/v1/problems")}
    tags = {t["slug"]: sorted(p["id"] for p in listing(user, "/api/v1/problems", tag=t["id"]))
            for t in listing(user, "/api/v1/tags")}
    assert any(tags.values()), "no tagged problem to compare"
    return problems, tags


def add_after_export(owner):
    """A problem only the first instance has, so that the comparison fails if it
    is still the one being served."""
    token, _ = csrf_of(owner, "/problems/new")
    expect(owner.request(QUIZ, "POST", "/problems", form={
        "csrf_token": token, "type": "open", "status": "draft",
        "prompt": "Added after the export.", "reference_answer": "Not restored."}), 303, what="save a later problem")


def check_archive(data, images):
    """The archive is complete: every picture, with the bytes the server serves."""
    with zipfile.ZipFile(io.BytesIO(data)) as z:
        missing = json.loads(z.read("missing.json"))["missing"]
        assert missing == [], f"missing from the export: {missing}"
        files = {name.removeprefix("images/"): hashlib.sha256(z.read(name)).hexdigest()
                 for name in z.namelist() if name.startswith("images/")}
    assert files == images, f"export holds {len(files)} pictures, want {len(images)}"


def export_and_restore(owner, images):
    """Exports from the running instance and imports into an empty one, which has
    its own database and bucket prefix, in place of it."""
    uid, (problems, tags) = user_id(owner), library(owner)
    headers, data = expect(owner.request(QUIZ, "GET", "/api/v1/export"), 200, what="export over HTTP")
    assert headers["Content-Type"] == "application/zip", headers["Content-Type"]
    check_archive(data, images)

    # The commands deploy/README.md gives. The image has no shell, so the
    # archive goes through standard output and input, outside the container.
    admin = ("run", "--rm", "-T", "quizzotic", "admin")
    config = ("--config", "/etc/quizzotic/quizzotic.yaml")
    archive = compose(*admin, "export", *config, "--user", uid, stdout=subprocess.PIPE).stdout
    check_archive(archive, images)
    ok(f"exported over HTTP and with admin export: {len(images)} pictures, same bytes")
    add_after_export(owner)

    restored = os.path.join(TMP, "restored.yaml")
    with open(restored, "w") as f:
        f.write("services:\n  quizzotic:\n    environment:\n"
                "      QUIZZOTIC_STORAGE_URL: sqlite:///data/restored.db\n"
                "      QUIZZOTIC_IMAGES_PREFIX: restored/\n")
    compose(*admin, "import", *config, files=(restored,), input=archive)
    compose("up", "-d", "--wait", "--wait-timeout", "180", files=(restored,))
    wait_healthz()

    # Web sessions are not exported; the Pocket ID one still works.
    again = Browser()
    again.jar[IDP] = dict(owner.jar[IDP])
    web_sign_in(again)
    assert user_id(again) == uid, "another user after the restore"
    restored_problems, restored_tags = library(again)
    assert restored_problems == problems, "the problems differ after the restore"
    assert restored_tags == tags, "the tags differ after the restore"
    assert pictures(again) == images, "the pictures differ after the restore"
    ok(f"restored into an empty instance: same user, {len(problems)} problems, "
       f"{len(tags)} tags, {len(images)} pictures")


def csrf_of(user, path):
    _, body = expect(user.request(QUIZ, "GET", path), 200, what=path)
    page = body.decode()
    return re.search(r'name="csrf_token" value="([^"]+)"', page).group(1), page


def review_art_quiz(owner):
    token, page = csrf_of(owner, "/quizzes")
    quiz = re.search(r'action="(/quizzes/[^"/]+/start)"', page[page.index("A walk through art"):]).group(1)
    headers, _ = expect(owner.request(QUIZ, "POST", quiz, form={"csrf_token": token, "order": "ordered"}),
                        302, 303, what="start quiz")
    _, body = expect(owner.request(QUIZ, "GET", headers["Location"]), 200, what="review page")
    src = re.search(r'<img[^>]+src="(/api/v1/images/[^"]+)"', body.decode()).group(1)
    expect(owner.request(QUIZ, "GET", src), 200, what="picture on the review page")


def add_in_editor(owner):
    token, _ = csrf_of(owner, "/problems/new")
    _, body = expect(owner.request(QUIZ, "POST", "/api/v1/images", body=png(40), headers={
        "Content-Type": "application/octet-stream", "X-CSRF-Token": token}), 201, what="editor upload")
    image = json.loads(body)["id"]
    expect(owner.request(QUIZ, "POST", "/problems", form={
        "csrf_token": token, "type": "open", "status": "live",
        "prompt": f"![A dark grey square](image:{image})\n\nWhat shade is this?",
        "reference_answer": "Dark grey."}), 303, what="save problem in the editor")
    return image


def add_over_mcp(token):
    image = mcp_call(token, "images_create", {"data": base64.b64encode(png(200)).decode()})["id"]
    mcp_call(token, "problems_create", {
        "type": "open", "status": "draft",
        "prompt": f"![A light grey square](image:{image})\n\nWhat shade is this?",
        "payload": {"reference_answer": "Light grey."}})
    return image


def run():
    VALUES.update({
        "QUIZZOTIC_HOST": QUIZ, "POCKET_ID_HOST": IDP, "URL_SCHEME": "https",
        "POCKET_ID_ENCRYPTION_KEY": base64.b64encode(secrets.token_bytes(32)).decode(),
        "GARAGE_ACCESS_KEY_ID": "GK" + secrets.token_hex(16),
        "GARAGE_SECRET_ACCESS_KEY": secrets.token_hex(32),
        "GARAGE_RPC_SECRET": secrets.token_hex(32),
    })
    compose("up", "-d", "--wait", "--wait-timeout", "180")
    ok("first start: all services healthy")

    compose("cp", "caddy:/data/caddy/pki/authorities/local/root.crt", CA)
    os.chmod(CA, 0o644)  # Quizzotic runs as another user
    trust = os.path.join(TMP, "trust-caddy.yaml")
    with open(trust, "w") as f:
        f.write("services:\n  quizzotic:\n    environment:\n      SSL_CERT_FILE: /caddy-ca.crt\n"
                f"    volumes:\n      - {CA}:/caddy-ca.crt:ro\n")
    FILES.append(trust)

    owner = Browser()
    wait_idp()
    VALUES["QUIZZOTIC_WEB_CLIENT_SECRET"] = set_up_pocket_id(owner)
    compose("up", "-d", "--wait", "--wait-timeout", "180")
    web_sign_in(owner)
    ok("owner signed in through Pocket ID")

    compose("restart", "quizzotic")
    wait_healthz()
    # The health probe still reaches quizzotic after its restart.
    compose("exec", "-T", "quizzotic-health", "curl", "-fsS", "http://quizzotic:8080/healthz")
    print()
    compose("run", "--rm", "quizzotic", "admin", "seed", "builtin:art-architecture",
            "--config", "/etc/quizzotic/quizzotic.yaml")
    before = pictures(owner)
    assert len(before) == PACK_IMAGES, f"{len(before)} pictures"
    ok(f"art pack seeded: {len(before)} pictures served to their owner")
    compose("exec", "-T", "garage", "/garage", "bucket", "info", "quizzotic")
    review_art_quiz(owner)
    ok("the art quiz shows a picture on the review page")

    other = second_user(owner)
    web_sign_in(other)
    assert pictures(other) == {}
    for image in before:
        expect(other.request(QUIZ, "GET", f"/api/v1/images/{image}/content"), 404, what="other user")
        expect(Browser().request(QUIZ, "GET", f"/api/v1/images/{image}/content"), 401, what="signed out")
    ok("another user gets 404 and a signed-out request 401")

    editor_image = add_in_editor(owner)
    mcp_image = add_over_mcp(agent_token(owner))
    before = pictures(owner)
    assert {editor_image, mcp_image} <= set(before)
    ok("an image added as the editor does, and one over MCP, each in a problem")

    compose("down")
    compose("up", "-d", "--wait", "--wait-timeout", "180")
    assert pictures(owner) == before
    ok("after down and up: all services healthy, same pictures, session still valid")

    export_and_restore(owner, before)
    compose("up", "-d", "--wait", "--wait-timeout", "180")  # back to the first instance
    wait_healthz()

    compose("stop", "garage")
    image = next(iter(before))
    expect(owner.request(QUIZ, "GET", f"/api/v1/images/{image}/content"), 503, what="bucket down")
    expect(owner.request(QUIZ, "GET", "/"), 200, what="Today with the bucket down")
    ok("bucket down: 503 for the picture, pages load")

    no_bucket = os.path.join(TMP, "no-bucket.yaml")
    with open(no_bucket, "w") as f:
        f.write('services:\n  quizzotic:\n    environment:\n      QUIZZOTIC_IMAGES_BUCKET: ""\n')
    compose("up", "-d", "--no-deps", "quizzotic", files=(no_bucket,))
    wait_healthz()
    expect(owner.request(QUIZ, "GET", f"/api/v1/images/{image}/content"), 501, what="no bucket")
    expect(owner.request(QUIZ, "GET", "/"), 200, what="Today without a bucket")
    ok("no bucket configured: 501 for the picture, pages load")


def main():
    start = time.time()
    try:
        run()
    except BaseException:
        compose("ps", "-a", check=False)
        compose("logs", "--tail", "60", check=False)
        raise
    finally:
        compose("down", "-v", "--remove-orphans", check=False)
        print(f"took {time.time() - start:.0f}s", flush=True)


if __name__ == "__main__":
    sys.exit(main())
