#!/usr/bin/env python3
"""Build deterministic wiki indices; --check compares without writing."""

from __future__ import annotations

import importlib.util
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
WIKI = ROOT / "wiki"
spec = importlib.util.spec_from_file_location("wiki_lint", ROOT / "scripts/wiki-lint.py")
assert spec and spec.loader
lint = importlib.util.module_from_spec(spec)
spec.loader.exec_module(lint)


def render() -> dict[str, str]:
    pages = {}
    for path in sorted(WIKI.rglob("*.md")):
        relative = path.relative_to(WIKI).as_posix()
        if relative.startswith(("index/", "raw/")):
            continue
        data = lint.parse_frontmatter(path.read_text())
        if not isinstance(data.get("capabilities"), list):
            raise ValueError(f"{path.relative_to(ROOT)}: capabilities должен быть списком")
        pages[relative] = data
    verified = max((str(data.get("verified", "")) for data in pages.values()), default="")
    if not verified:
        raise ValueError("Нет проверенных страниц для индекса")

    def header(title: str) -> list[str]:
        return ["---", "kind: index", f"title: {title}", "owner: generated",
                f"verified: {verified}", "capabilities: []", "---", "",
                f"# {title}", "", "Сгенерировано. Источник — OpenSpec и метаданные вики.",
                "Дата — последняя дата проверки ручных страниц, не дата генерации.", ""]

    roots = [ROOT / "openspec/specs"]
    changes = ROOT / "openspec/changes"
    active = sorted(path for path in changes.iterdir()
                    if path.is_dir() and path.name != "archive") if changes.is_dir() else []
    roots.extend(path / "specs" for path in active)
    capabilities = {}
    for base in roots:
        if base.is_dir():
            for path in sorted(base.glob("*/spec.md")):
                capabilities.setdefault(path.parent.name, []).append(path)
    lines = header("Возможности") + ["| Capability | Спецификация | Страницы |", "|---|---|---|"]
    for name, paths in sorted(capabilities.items()):
        sources = ", ".join(f"[{path.relative_to(ROOT)}](../../{path.relative_to(ROOT)})" for path in paths)
        references = ", ".join(f"[{name_}](../{name_})" for name_, data in pages.items()
                               if name in data.get("capabilities", [])) or "—"
        lines.append(f"| {name} | {sources} | {references} |")
    output = {"capabilities.md": "\n".join(lines) + "\n"}
    lines = header("Changes") + ["| Change | Состояние | Предложение |", "|---|---|---|"]
    archived = sorted((changes / "archive").iterdir()) if (changes / "archive").is_dir() else []
    for path, state in [(x, "в работе") for x in active] + [(x, "в архиве") for x in archived if x.is_dir()]:
        proposal = path / "proposal.md"
        if not proposal.is_file():
            raise ValueError(f"{proposal.relative_to(ROOT)}: отсутствует предложение")
        lines.append(f"| {path.name} | {state} | [proposal](../../{proposal.relative_to(ROOT)}) |")
    output["changes.md"] = "\n".join(lines) + "\n"
    return output


def main() -> int:
    if sys.argv[1:] not in ([], ["--check"]):
        print("Допустим только аргумент --check", file=sys.stderr)
        return 2
    try:
        expected = render()
    except ValueError as error:
        print(error, file=sys.stderr)
        return 1
    index = WIKI / "index"
    actual = {path.relative_to(index).as_posix(): path.read_text()
              for path in index.rglob("*") if path.is_file()} if index.is_dir() else {}
    if sys.argv[1:]:
        mismatched = sorted(key for key in expected.keys() | actual.keys()
                            if expected.get(key) != actual.get(key))
        if mismatched:
            print("Индекс разошёлся с источниками: " + ", ".join(mismatched))
            return 1
        print("Индекс совпадает с источниками.")
        return 0
    extras = actual.keys() - expected.keys()
    if extras:
        print("Лишние файлы индекса: " + ", ".join(sorted(extras)), file=sys.stderr)
        return 1
    index.mkdir(parents=True, exist_ok=True)
    for name, contents in expected.items():
        if actual.get(name) != contents:
            (index / name).write_text(contents)
    print("Индекс вики пересобран.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
