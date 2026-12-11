---
kind: runbook
title: Запуск и диагностика
owner: haspadar
verified: 2026-12-11
capabilities: [http-fetch, browser-fetch]
---

# Запуск и диагностика

Команды выполняются из клона репозитория.

```sh
docker compose up --build -d
docker compose ps
docker compose logs pylesos
```

Compose публикует HTTP API на `127.0.0.1:3030`. У сервиса нет собственной аутентификации. Доступ к нему ограничивают loopback или доверенной сетью. Образ включает Chromium с песочницей и выполняется от непривилегированного пользователя.

Проверить живой контейнер можно запросами из [быстрого старта](../../README.md#first-request). Для проверки в CI скрипт [check-container.sh](../../scripts/check-container.sh) поднимает локальную страницу и выполняет обе загрузки через Compose.

На машине разработки `go run . serve --headed` открывает Chromium для отладки. Контейнерный сценарий использует headless.
