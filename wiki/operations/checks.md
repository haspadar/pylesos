---
kind: guide
title: Проверки и изменения
owner: haspadar
verified: 2026-12-11
capabilities: [project-documentation]
---

# Проверки и изменения

`make check` проверяет Go, включая форматирование, линтер, сборку, race detector и покрытие. Перед отправкой ветки установленный pre-push запускает проверки Go и документации. GitHub Actions дополнительно проверяет Compose, собирает образ, выполняет HTTP- и браузерные сценарии, сканирует уязвимости и секреты. Отчёт Trivy диагностический. [Настройка CI](../../.github/workflows/checks.yml)

`make docs-check` проверяет вики, неизменность сгенерированного индекса и OpenSpec. Требуются Python 3.11+ и Node.js 24 LTS с npm. Версия OpenSpec закреплена в [Makefile](../../Makefile).

## Изменение требований

1. Сформулировать наблюдаемый результат и создать change до реализации
2. Заполнить proposal, дельты specs и задачи
3. Проверить поведение, сверить связанные страницы и архивировать change в том же PR
4. Пересобрать индекс и проверить документацию

Для вызова `openspec` напрямую установите [CLI OpenSpec](https://github.com/Fission-AI/OpenSpec#installation).
Команды Make сами запускают закреплённую версию через npm.

```sh
openspec new change describe-change
openspec validate describe-change --strict
openspec archive describe-change --yes
make wiki-after-archive CHANGE=describe-change
make wiki-index
make docs-check
```

После архивации `wiki-after-archive` показывает страницы с соответствующей привязкой. Содержимое страниц и дату проверки обновляют после сравнения с фактическим поведением.
