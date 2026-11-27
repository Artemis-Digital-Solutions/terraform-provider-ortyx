#!/usr/bin/env python3
"""Builds the static Terraform provider registry served at registry.ortyx.cloud.

Terraform's provider registry protocol is three kinds of JSON document, so the whole registry is static files:

  /.well-known/terraform.json                                  service discovery
  /v1/providers/<namespace>/<type>/versions                    every version and its platforms
  /v1/providers/<namespace>/<type>/<version>/download/<os>/<arch>   where to get one build, and how to verify it

The builds themselves stay on GitHub Releases (made by goreleaser); this only points at them. Every non-draft release
with a SHA256SUMS, its .sig and the registry manifest is listed. Signing keys are the public keys in registry/keys/,
named <KEY ID>.asc; all of them are offered for every version, so a rotated key keeps old releases installable.

Usage: build.py <output directory>. Reads GITHUB_REPOSITORY and (optionally) GITHUB_TOKEN.
"""
import json
import os
import pathlib
import re
import sys
import urllib.request

NAMESPACE = "artemis-digital-solutions"
TYPE = "ortyx"
PROJECT = "terraform-provider-ortyx"
HOST = "registry.ortyx.cloud"
REPOSITORY = os.environ.get("GITHUB_REPOSITORY", "Artemis-Digital-Solutions/terraform-provider-ortyx")
HERE = pathlib.Path(__file__).resolve().parent


def fetch(url):
    request = urllib.request.Request(url, headers={"Accept": "application/vnd.github+json", "User-Agent": PROJECT})
    token = os.environ.get("GITHUB_TOKEN")
    if token and url.startswith("https://api.github.com/"):
        request.add_header("Authorization", f"Bearer {token}")
    with urllib.request.urlopen(request, timeout=60) as response:
        return response.read()


def releases():
    page = 1
    while True:
        batch = json.loads(fetch(f"https://api.github.com/repos/{REPOSITORY}/releases?per_page=100&page={page}"))
        yield from batch
        if len(batch) < 100:
            return
        page += 1


def signing_keys():
    keys = []
    for path in sorted((HERE / "keys").glob("*.asc")):
        keys.append({"key_id": path.stem.upper(), "ascii_armor": path.read_text()})
    if not keys:
        sys.exit("registry/keys/ has no public keys")
    return keys


def write(out, relative, document):
    path = out / relative
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(document, indent=2) + "\n")


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    out = pathlib.Path(sys.argv[1])
    out.mkdir(parents=True, exist_ok=True)
    keys = signing_keys()
    base = f"v1/providers/{NAMESPACE}/{TYPE}"
    versions = []

    for release in releases():
        if release.get("draft"):
            continue
        version = release["tag_name"].removeprefix("v")
        assets = {asset["name"]: asset["browser_download_url"] for asset in release.get("assets", [])}
        sums_name = f"{PROJECT}_{version}_SHA256SUMS"
        manifest_name = f"{PROJECT}_{version}_manifest.json"
        if sums_name not in assets or sums_name + ".sig" not in assets or manifest_name not in assets:
            print(f"skipping {release['tag_name']}: no SHA256SUMS, signature or manifest", file=sys.stderr)
            continue
        protocols = json.loads(fetch(assets[manifest_name]))["metadata"]["protocol_versions"]
        pattern = re.compile(rf"^{re.escape(PROJECT)}_{re.escape(version)}_([a-z0-9]+)_([a-z0-9]+)\.zip$")
        platforms = []
        for line in fetch(assets[sums_name]).decode().splitlines():
            if not line.strip():
                continue
            shasum, filename = line.split()
            match = pattern.match(filename)
            if not match or filename not in assets:
                continue
            os_name, arch = match.groups()
            platforms.append({"os": os_name, "arch": arch})
            write(out, f"{base}/{version}/download/{os_name}/{arch}", {
                "protocols": protocols,
                "os": os_name,
                "arch": arch,
                "filename": filename,
                "download_url": assets[filename],
                "shasums_url": assets[sums_name],
                "shasums_signature_url": assets[sums_name + ".sig"],
                "shasum": shasum,
                "signing_keys": {"gpg_public_keys": keys},
            })
        if platforms:
            platforms.sort(key=lambda p: (p["os"], p["arch"]))
            versions.append({"version": version, "protocols": protocols, "platforms": platforms})
            print(f"{release['tag_name']}: {len(platforms)} platforms")

    if not versions:
        sys.exit("no publishable releases found")
    write(out, f"{base}/versions", {"versions": versions})
    write(out, ".well-known/terraform.json", {"providers.v1": "/v1/providers/"})
    latest = versions[0]["version"]
    (out / "index.html").write_text(f"""<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Ortyx Terraform registry</title>
<style>body{{font:16px/1.5 system-ui,sans-serif;max-width:42rem;margin:3rem auto;padding:0 1rem;color:#1a1a1a;background:#fff}}
pre{{background:#f4f4f5;padding:1rem;overflow-x:auto;border-radius:6px}}
@media (prefers-color-scheme: dark){{body{{color:#e4e4e7;background:#18181b}}pre{{background:#27272a}}a{{color:#93c5fd}}}}</style>
</head><body>
<h1>Ortyx Terraform registry</h1>
<p>Terraform provider registry for <a href="https://github.com/{REPOSITORY}">{PROJECT}</a>. Latest version: <strong>{latest}</strong>.</p>
<pre>terraform {{
  required_providers {{
    ortyx = {{
      source  = "{HOST}/{NAMESPACE}/{TYPE}"
      version = "~&gt; {".".join(latest.split(".")[:2])}"
    }}
  }}
}}</pre>
<p>Documentation: <a href="https://github.com/{REPOSITORY}/tree/main/docs">docs/</a> in the repository.</p>
</body></html>
""")


if __name__ == "__main__":
    main()
