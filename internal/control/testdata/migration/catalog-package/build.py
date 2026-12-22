"""Deterministic catalog-package sample with two non-secret inputs."""

import json
import os
from pathlib import Path


def package(flavor, verbose):
    if flavor not in {"basic", "canary"} or verbose not in {"true", "false"}:
        raise ValueError("invalid catalog options")
    items = ["stable"] + (["preview"] if flavor == "canary" else [])
    return {"flavor": flavor, "items": items, "verbose": verbose == "true"}


assert package("basic", "false") == {"flavor": "basic", "items": ["stable"], "verbose": False}
assert package("canary", "true")["items"] == ["stable", "preview"]
data = package(os.environ["FLAVOR"], os.environ["VERBOSE"])
out = Path("out")
out.mkdir(exist_ok=True)
(out / "catalog.json").write_text(json.dumps(data, sort_keys=True) + "\n", encoding="utf-8")
print("unit PASS")
