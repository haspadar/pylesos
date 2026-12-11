#!/usr/bin/env python3
"""Проверяет вики. Валит на том, что делает её вредной, и лишь сообщает о том,
что делает её неполной.

Валит:  битые внутренние ссылки, отсутствующий frontmatter, секреты, ручные правки в index/.
Сообщает: capability без страницы, страницы за горизонтом, недостижимые страницы.

Разделение намеренное. Capability без страницы — нормальное состояние в день, когда она
появилась; падение на этом заставляло бы писать заглушку раньше, чем появилось знание.
Битая ссылка нормальным состоянием не бывает никогда.

Запуск: python3 scripts/wiki-lint.py
"""

from __future__ import annotations

import re
import sys
from datetime import date
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
WIKI = ROOT / "wiki"

STALE_DAYS = 90
KINDS = ("guide", "runbook", "research", "index")

# Ловим форму секрета, а не конкретные значения: список известных ключей устаревает ровно
# тогда, когда заводят новый.
SECRET_PATTERNS: tuple[tuple[re.Pattern[str], str], ...] = (
    (re.compile(r"\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{40,})\b"), "похоже на токен GitHub"),
    (re.compile(r"\b(?:AKIA|ASIA)[A-Z0-9]{16}\b"), "похоже на идентификатор ключа AWS"),
    (re.compile(r"\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b"), "похоже на JWT"),
    (re.compile(r"""-u\s+["']?[\w.-]+:[^\s"']{6,}"""), "логин:пароль в команде"),
    # Подстановка переменной ($VAR, ${VAR}, <плейсхолдер>) — это ПРАВИЛЬНЫЙ способ показать
    # команду без секрета. Ругаться на него нельзя: линтер, мешающий писать верно,
    # начинают обходить.
    (
        re.compile(
            r"""(?:password|passwd|secret|api[_-]?key|token)["\']?\s*[:=]\s*["'`]?"""
            r"""(?!\$\{?[A-Za-z_]|<)[A-Za-z0-9!@#$%^&*_\-]{6,}""",
            re.IGNORECASE,
        ),
        "значение секрета",
    ),
    # Пара «логин / пароль» в бэктиках: форма, в которой секрет попадает в таблицу,
    # где ни одно из правил выше его не видит.
    #
    # Второй элемент обязан выглядеть ЗНАЧЕНИЕМ, а не именем: перечисления вида
    # `nginx`/`php` или `LOGIN`/`PASSWORD` — обычная проза, и ловить их нельзя.
    # Признак значения: пунктуация, характерная для пароля, либо смесь регистра с цифрами.
    # Набор пунктуации намеренно узкий: скобки, точки, `<>` — синтаксис кода, а не пароля.
    (
        re.compile(
            r"`[\w.+-]{3,}`\s*/\s*`(?=[^`\s]{6,}`)"
            r"(?:[^`\s]*[!@#$%^&*?~][^`\s]*"
            r"|(?=[^`\s]*[a-z])(?=[^`\s]*[A-Z])(?=[^`\s]*\d)[^`\s]+)`"
        ),
        "пара логин/пароль в бэктиках",
    ),
    # `ключ:значение` в бэктиках — форма basic-auth из curl, перенесённая в текст.
    # Значение должно выглядеть СЛУЧАЙНЫМ, а не читаемым: имена переменных конфигурации
    # и команд устроены так же, но секретом не являются. Признак случайности —
    # цифра вперемешку с буквами.
    (
        re.compile(
            r"`[\w.-]+:(?=[a-z0-9-]*\d)(?=[a-z0-9-]*[a-f])[a-f0-9-]{12,}`",
            re.IGNORECASE,
        ),
        "пара ключ:секрет в бэктиках",
    ),
    # base64 требует смешанного регистра И цифр: без этого под правило попадают
    # длинные имена и идентификаторы. Приватные ключи и ssh-ключи ловятся тем же:
    # тело ключа — это base64.
    (
        re.compile(
            r"\b(?=[A-Za-z0-9+/]*[a-z])(?=[A-Za-z0-9+/]*[A-Z])(?=[A-Za-z0-9+/]*\d)"
            r"[A-Za-z0-9+/]{40,}={0,2}\b"
        ),
        "похоже на base64-секрет",
    ),
)

PERSONAL_TOOL_RE = re.compile(r"Bitwarden|BW_SESSION|bw (?:get|list)|/bw-", re.IGNORECASE)

REFERENCE_DEF_RE = re.compile(r"^\s*\[[^\]]+\]:\s*<?([^\s>]+)>?", re.MULTILINE)
LINK_RE = re.compile(r"\[[^\]]*\]\(([^)]+)\)")
EXTERNAL_RE = re.compile(r"^(https?:|mailto:|#)")
FRONTMATTER_LINE_RE = re.compile(r"^([a-z_]+):\s*(.*)$")
DATE_RE = re.compile(r"^\d{4}-\d{2}-\d{2}$")


def secret_description(line: str) -> str | None:
    if PERSONAL_TOOL_RE.search(line):
        return "назван личный инструмент доступа"
    if re.search(r"-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----", line):
        return "приватный ключ"
    if re.search(r'"(?:password|passwd|secret|api[_-]?key|token)"\s*:\s*"(?!\$|<)[^"\n]+"', line, re.IGNORECASE):
        return "значение секрета в JSON"
    for pattern, description in SECRET_PATTERNS:
        if pattern.search(line):
            return description
    return None


def parse_frontmatter(contents: str) -> dict[str, object]:
    """Свой минимальный парсер: нужны строки и плоские списки, тащить ради этого
    YAML-зависимость незачем.
    """
    if not contents.startswith("---\n"):
        return {}

    end = contents.find("\n---", 4)
    if end == -1:
        return {}

    data: dict[str, object] = {}
    for line in contents[4:end].split("\n"):
        match = FRONTMATTER_LINE_RE.match(line)
        if match is None:
            continue

        key, value = match.group(1), match.group(2).strip()
        if value.startswith("[") and value.endswith("]"):
            inner = value.strip("[]").strip()
            data[key] = [item.strip() for item in inner.split(",")] if inner else []
            continue

        data[key] = value.strip("\"'")

    return data


def wiki_files() -> list[Path]:
    return sorted(WIKI.rglob("*.md"))


def read_page(file: Path) -> tuple[str, str | None]:
    """Содержимое страницы и жалоба, если её пришлось читать с потерями.

    Не-UTF-8 в markdown — это почти всегда сломанная кодировка при копировании из
    терминала, и линтер обязан о ней СКАЗАТЬ, а не упасть трейсбеком: упавший линтер не
    проверит ни секреты, ни ссылки в остальных файлах. Читаем с заменой негодных байтов,
    чтобы проверки на секреты всё же отработали — утечка не должна пережить кривой байт.
    """
    raw = file.read_bytes()
    try:
        return raw.decode("utf-8"), None
    except UnicodeDecodeError as error:
        return (
            raw.decode("utf-8", errors="replace"),
            f"{file.relative_to(ROOT)}: не UTF-8 ({error.reason} на байте {error.start})",
        )


def main() -> int:
    if not WIKI.is_dir():
        print("Папки wiki/ нет.", file=sys.stderr)

        return 1

    errors: list[str] = []
    notices: list[str] = []

    files = wiki_files()
    link_graph: dict[Path, list[Path]] = {}
    today = date.today()

    for file in files:
        contents, encoding_error = read_page(file)
        if encoding_error is not None:
            errors.append(encoding_error)
        shown = file.relative_to(ROOT)
        relative_to_wiki = file.relative_to(WIKI).as_posix()
        is_generated = relative_to_wiki.startswith("index/")
        # raw/ — сырьё до разбора, правил там намеренно нет: требование структуры подняло бы
        # порог записи ровно там, где он должен быть нулевым. README самой папки — обычная
        # страница.
        is_raw = (
            relative_to_wiki.startswith("raw/") and relative_to_wiki != "raw/README.md"
        )
        lines = contents.split("\n")

        # Секреты проверяем и в raw/ — там нет линтера на форму, но утечка одинаково
        # необратима.
        if is_raw:
            for number, line in enumerate(lines, start=1):
                description = secret_description(line)
                if description:
                    errors.append(f"{shown}:{number}: {description}")

            continue

        # 1. Frontmatter
        frontmatter = parse_frontmatter(contents)

        if not frontmatter:
            errors.append(f"{shown}: нет frontmatter")
        else:
            for required in ("kind", "title", "owner", "verified"):
                if not frontmatter.get(required):
                    errors.append(f"{shown}: во frontmatter нет поля `{required}`")

            kind = frontmatter.get("kind")
            if not isinstance(kind, str) or kind not in KINDS:
                errors.append(f"{shown}: неизвестный kind `{kind}`")

            declared = frontmatter.get("capabilities")
            if not isinstance(declared, list):
                errors.append(f"{shown}: capabilities должен быть плоским списком")
            if kind == "index" and not is_generated:
                errors.append(f"{shown}: kind index допустим только в index/")
            if is_generated and kind != "index":
                errors.append(f"{shown}: в index/ нужен kind index")
            verified = frontmatter.get("verified")
            try:
                if not isinstance(verified, str) or not DATE_RE.fullmatch(verified):
                    raise ValueError
                verified_date = date.fromisoformat(verified)
                if verified_date > today:
                    raise ValueError
            except ValueError:
                errors.append(f"{shown}: verified не действительная дата проверки")
            else:
                age = (today - verified_date).days
                if kind in ("guide", "runbook") and age > STALE_DAYS:
                    notices.append(f"{shown}: не проверялась {age} дней")

        # 2. Ручные правки в сгенерированном
        if is_generated and "Сгенерировано." not in contents:
            errors.append(f"{shown}: лежит в index/, но не помечен как сгенерированный")

        # 3. Секреты
        for number, line in enumerate(lines, start=1):
            description = secret_description(line)
            if description:
                errors.append(f"{shown}:{number}: {description}")

        # 4. Ссылки
        for match in [*LINK_RE.finditer(contents), *REFERENCE_DEF_RE.finditer(contents)]:
            raw_target = match.group(1).strip()
            if EXTERNAL_RE.match(raw_target):
                continue

            # Якорь отбрасываем: проверяем существование файла, не раздела в нём.
            target = raw_target.split("#")[0]
            if not target:
                continue

            resolved = (file.parent / target).resolve()
            if not resolved.exists():
                line_number = contents.count("\n", 0, match.start()) + 1
                errors.append(f"{shown}:{line_number}: битая внутренняя ссылка")
                continue

            if not resolved.is_relative_to(WIKI):
                continue

            # Ссылка на папку делает достижимым всё, что в ней лежит: читатель, пришедший
            # в раздел, видит его содержимое.
            if resolved.is_dir():
                link_graph.setdefault(file, []).extend(sorted(resolved.glob("*.md")))
                continue

            link_graph.setdefault(file, []).append(resolved)

    # 5. Достижимость из README
    entry = WIKI / "README.md"
    if not entry.is_file():
        errors.append("wiki/README.md: нет точки входа")
    else:
        reached: set[Path] = set()
        queue = [entry]
        while queue:
            current = queue.pop()
            if current in reached:
                continue
            reached.add(current)
            queue.extend(link_graph.get(current, []))

        for file in files:
            # Записи в raw/ не должны быть в оглавлении: это сырьё до разбора, а не страницы.
            relative_to_wiki = file.relative_to(WIKI).as_posix()
            if (
                relative_to_wiki.startswith("raw/")
                and relative_to_wiki != "raw/README.md"
            ):
                continue

            if file not in reached:
                notices.append(f"{file.relative_to(ROOT)}: не достижима из README.md")

    # Capabilities exist in the base specifications or an active change.
    spec_roots = [ROOT / "openspec/specs"]
    changes = ROOT / "openspec/changes"
    if changes.is_dir():
        spec_roots.extend(path / "specs" for path in changes.iterdir()
                          if path.is_dir() and path.name != "archive")
    existing = {path.name for base in spec_roots if base.is_dir()
                for path in base.iterdir() if (path / "spec.md").is_file()}
    covered: set[str] = set()
    for file in files:
        declared = parse_frontmatter(read_page(file)[0]).get("capabilities", [])
        if isinstance(declared, list):
            covered.update(declared)
    for capability in sorted(covered - existing):
        errors.append(f"объявлена несуществующая capability {capability}")
    for capability in sorted(existing - covered):
        notices.append(f"capability без страницы: {capability}")

    # Safe artifacts are still text and can leak credentials, including raw JSON.
    for file in sorted(WIKI.rglob("*")):
        if not file.is_file() or file.suffix == ".md":
            continue
        if file.suffix not in (".json", ".txt", ".yaml", ".yml", ".csv"):
            errors.append(f"{file.relative_to(ROOT)}: непроверяемый формат артефакта")
            continue
        contents, encoding_error = read_page(file)
        if encoding_error:
            errors.append(encoding_error)
        for number, line in enumerate(contents.splitlines(), 1):
            description = secret_description(line)
            if description:
                errors.append(f"{file.relative_to(ROOT)}:{number}: {description}")

    # --- вывод ---------------------------------------------------------------

    if notices:
        print("Замечания (не валят сборку):")
        for notice in notices:
            print(f"  {notice}")
        print()

    if errors:
        print("Ошибки:")
        for error in errors:
            print(f"  {error}")
        print(f"\nОшибок: {len(errors)}")

        return 1

    print(f"Вики в порядке: {len(files)} страниц, ошибок нет.")

    return 0


if __name__ == "__main__":
    sys.exit(main())
