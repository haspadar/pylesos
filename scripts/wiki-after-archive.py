#!/usr/bin/env python3
"""List pages affected by an archived capability change; never modify pages."""

from __future__ import annotations

import importlib.util
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("wiki_lint", ROOT / "scripts/wiki-lint.py")
assert spec and spec.loader
lint = importlib.util.module_from_spec(spec)
spec.loader.exec_module(lint)


def main() -> int:
    if len(sys.argv) != 2:
        print("Укажи имя заархивированного change", file=sys.stderr)
        return 2
    archive = ROOT / "openspec/changes/archive"
    matches = [path for path in archive.iterdir()
               if path.is_dir() and (path.name == sys.argv[1] or path.name[11:] == sys.argv[1])] if archive.is_dir() else []
    if len(matches) != 1:
        print("Не найден единственный архивный change", file=sys.stderr)
        return 1
    capabilities = {path.parent.name for path in (matches[0] / "specs").glob("*/spec.md")}
    if not capabilities:
        print("Change не объявляет capabilities; требуется ручная сверка вики.")
    for path in sorted((ROOT / "wiki").rglob("*.md")):
        if path.relative_to(ROOT / "wiki").parts[0] in ("index", "raw"):
            continue
        data = lint.parse_frontmatter(path.read_text())
        if capabilities.intersection(data.get("capabilities", [])):
            action = "дописать статус, сохранить замер" if data.get("kind") == "research" else "сверить описание и дату проверки"
            print(f"{path.relative_to(ROOT)}: {action}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
