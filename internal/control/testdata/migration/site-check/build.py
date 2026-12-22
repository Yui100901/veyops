"""Deterministic site-check sample. No network access or third party packages."""

from html import escape
from pathlib import Path


def render(title):
    return f"<!doctype html><title>{escape(title)}</title><main>ready</main>\n"


assert render("A&B") == "<!doctype html><title>A&amp;B</title><main>ready</main>\n"
page = render("Site")
assert page.count("<title>Site</title>") == 1
out = Path("out")
out.mkdir(exist_ok=True)
(out / "index.html").write_text(page, encoding="utf-8")
print("render PASS, title PASS")
