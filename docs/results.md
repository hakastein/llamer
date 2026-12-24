# Результат

## Артефакты

Каждый запуск создаёт каталог `.llamer/<дата>_<время>/` в корне репозитория. Git игнорирует `.llamer/`.

| Файл | Содержание |
|---|---|
| `result.yaml` | Результат, тот же текст выводится в stdout |
| `report.md` | Отчёт для чтения |
| `task.diff` | Проверенные изменения |
| `cost.json` | Расход по этапам |
| `journal/` | Записи этапов |
| `journal-attempts/` | Записи попыток, прерванных по лимиту |
| `<этап>.jsonl`, `<этап>.raw.jsonl` | События этапа в общей форме и вывод CLI без обработки |
| `<этап>.prompt.md` | Промпт этапа |
| `sessions/<этап>/` | Сессии CLI без учётных данных |

С `--publish gitlab` файлы `result.yaml` и `report.md` не создаются.

## Формат YAML

```yaml
version: 3
input: revisions
head: <sha>
ok: true
base: <sha>
assessment: { nature: behavioral, risk: medium, level: 2, reason: … }
findings:
  - id: 1
    stage: logic·claude-pool
    driver: claude-1
    file: src/Order.php
    line: 4
    lineEnd: 4
    deleted: false
    severity: major
    severityReason: …
    text: |-
      Что не так.
      Как это решить.
    suggestion: null
    related: [{ file: src/Order.php, line: 4, lineEnd: 4 }]
    trace: null
summaries: [{ stage: logic·claude-pool, text: … }]
resolvedThreads: [{ id: <id треда>, place: src/Order.php:4, reason: … }]
gaps: []
notices: []
cost: { usd: 0.42, usdKnown: true, turns: 31, tokens: 512000, contextTokens: 90000, durationMs: 240000 }
limits:
  claude-1:
    status: allowed
    reason: null
    windows:
      five_hour: { usedPercent: 45, resetsAt: 1794480600 }
      seven_day: { usedPercent: 58, resetsAt: 1794787200 }
  codex-1: { status: rejected, reason: workspace_member_credits_depleted, windows: {} }
stages:
  - name: logic·claude-pool
    driver: claude-1
    model: claude-sonnet-5-5
    effort: high
    ok: true
    usd: 0.21
    resume: CLAUDE_CONFIG_DIR=… claude -p --resume <id> --model … --effort …
report: /путь/.llamer/…/report.md
result: /путь/.llamer/…/result.yaml
artifacts: /путь/.llamer/…
```

| Поле | Описание |
|---|---|
| `version` | Версия формата: `3`. Увеличивается, когда поле удаляют, переименовывают или меняют его смысл. |
| `input` | `gitlab` (`--mr`) или `revisions`. |
| `head`, `base` | Голова и база проверенных изменений. Для `worktree` и `index` голова — коммит-снимок. |
| `ok` | `false` — ревью сорвано, см. [Срыв ревью](#срыв-ревью). |
| `assessment` | Вердикт `assess`: `nature`, `risk`, `level`, `reason`. |
| `findings` | Находки без повторов и без опровергнутых. |
| `summaries` | Сводки `logic` и этапов проекта. |
| `resolvedThreads` | Треды с исправленными проблемами, только с `--mr`: `id`, `place` (`файл:строка`), `reason`. |
| `gaps` | Что осталось непроверенным: сорванные и остановленные этапы, находки без вердикта `skeptic`. |
| `notices` | Сорванные и неготовые ветки `parallel` с `require: "any"`, если этап отработал в другой ветке. |
| `cost` | Цена и токены. `usdKnown: false` — цена части этапов неизвестна, `usd` — сумма известных. |
| `limits` | [Лимиты подписки](#лимиты-подписки) по профилям. |
| `stages` | Попытки этапов: профиль, модель, усилие, успех, причина срыва, цена, команда `resume`. |
| `report`, `result`, `artifacts` | Пути к отчёту, результату и каталогу запуска. |

Код выхода `1` дают сорванные этапы. Остановленный этап и находка без вердикта попадают в `gaps` при коде `0`, поэтому для
проверки полноты читайте `gaps`.

Если изменений нет, `findings` и `stages` пусты, `assessment` — `null`, `cost` нулевой.

### Находка

| Поле | Описание |
|---|---|
| `id` | Номер находки. |
| `stage` | Этап (`logic`) или его экземпляр на маршруте `parallel` (`logic·claude-pool`). |
| `driver` | Профиль из `drivers`. |
| `file`, `line`, `lineEnd` | Путь от корня репозитория и строки фрагмента включительно. |
| `deleted` | `true` — удалённые строки с номерами из старой версии файла. |
| `severity` | `minor`, `major` или `critical` с учётом пересмотра `skeptic`. |
| `severityReason` | Обоснование важности. |
| `text` | Описание проблемы и способ исправления. |
| `suggestion` | Полная замена фрагмента или `null`. |
| `related` | Связанные места кода: `{ file, line, lineEnd }`, строки могут быть `null`. |
| `trace` | Цепочка рассуждений или `null`. |

### Лимиты подписки

`limits` содержит последние сведения о лимитах, полученные от каждого профиля. Профиль без таких сведений отсутствует.

| Поле | Описание |
|---|---|
| `status` | `allowed`, `allowed_warning` (лимит на исходе) или `rejected` (исчерпан). |
| `reason` | Причина отказа от CLI или `null`. |
| `windows` | Окна лимита `five_hour` и `seven_day`. Окно другой длины называется `<минуты>_minutes`. `usedPercent` — использовано в процентах, `resetsAt` — время сброса в unix-секундах. |

## Срыв ревью

Сорванное ревью возвращает `ok: false`, `failure: { reason, detail, text }`, пустой `findings` и `limits`. Записанные
находки остаются в журнале. Так завершается ревью, в котором не отработал `assess` или не удалось отобрать изменения.

Срыв другого этапа ревью не останавливает: результат содержит `ok: true` и запись в `gaps`.

| `reason` | Причина |
|---|---|
| `auth` | Вход драйвера недействителен. |
| `rate_limit` | Исчерпан лимит подписки. |
| `timeout` | Этап превысил [лимит времени](configuration.md#ключи). |
| `died` | Процесс этапа завершился без результата. |
| `killed:<сигнал>` | Процесс этапа завершён сигналом. |
| `scope` | Не удалось отделить изменения задачи. |
| `other` | Другая ошибка. |

## Продолжение сессии этапа

Команда `resume` из `stages` открывает сессию этапа. Допишите вопрос в одинарных кавычках:

```sh
<resume> 'почему ты не проверил src/Order.php?'
```

Команда может создать в `sessions/<этап>/` символическую ссылку на ваши учётные данные. Удалите её перед передачей
артефактов.
