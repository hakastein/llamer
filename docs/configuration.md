# Конфигурация

Конфиг проекта — `.llamer.json` в корне репозитория. Минимальный вариант:

```json
{
  "version": 3,
  "driver": "claude",
  "drivers": { "claude": { "type": "claude" } }
}
```

Конфиг проверяется по [JSON Schema](../internal/config/schema.json) до запуска этапов. Неизвестный ключ и неизвестная
версия — ошибка.

## Ключи

| Ключ | Описание | По умолчанию |
|---|---|---|
| `version` | Версия схемы: `3`. | обязателен |
| `driver` | Маршрут из `drivers` для всех этапов. Этап может указать свой `driver`. | обязателен |
| `drivers` | Профили CLI и маршруты между ними, см. [Профили и маршруты](#профили-и-маршруты). | обязателен |
| `skillPaths` | Каталоги скиллов. Скилл — подкаталог с `SKILL.md`. Пути считаются от каталога конфига, `~` и `${VAR}` раскрываются. Незаданная переменная и один скилл в двух каталогах — ошибка. Если имя совпадает со встроенным скиллом, используется встроенный. | `[]` |
| `allow` | Команды, разрешённые всем этапам: префиксы из слов без метасимволов оболочки (`"rg"`, `"git log"`). Команда `review` разрешена всегда. | `[]` |
| `prompt` | Дополнения к промпту этапов. `protocol` добавляется в раздел «How This Run Works», `plan` заменяет план по умолчанию в разделе «Your Plan». Здесь описывают инструменты навигации по коду, разрешённые в `allow`. | `{}` |
| `prices` | Справочник цен моделей в формате [LiteLLM](https://github.com/BerriAI/litellm/blob/main/model_prices_and_context_window.json): URL или путь от каталога конфига. Загружается, если CLI профиля не сообщает цену сам. Без справочника цена выводится как `$?`. | справочник LiteLLM на GitHub |
| `timeout` | Лимит времени одной попытки этапа: длительность вида `30m` или `1h30m`. По истечении этап останавливается с причиной `timeout`. | `20m` |
| `stages` | Настройки встроенных этапов и свои этапы. | `{}` |

## Этапы

В таблице перечислены встроенные этапы. Они есть в LLaMer сразу, описывать их в конфиге не нужно, отключить нельзя. Этап
пропускается, если ему нечего проверять: например, `tests` — когда в изменениях нет тестов.

Чтобы изменить настройки встроенного этапа, добавьте в `stages` ключ с его именем. Ключ с другим именем создаёт
[свой этап](#свой-этап).

| Встроенный этап | Что делает | Скилл | Уровень | Файлы |
|---|---|---|---|---|
| `assess` | Оценивает риск и выбирает уровень | `assessing-review-scope` | 1 | — |
| `threads` | Закрывает треды с исправленными проблемами | — | 1 | — |
| `logic` | Проверяет соответствие задаче и последствия изменения для данных и доступа | `reviewing-business-logic` | `"assessed"` | все |
| `quality` | Проверяет архитектуру и стоимость поддержки кода | `reviewing-code-quality` | 2 | все |
| `comments` | Проверяет добавленные комментарии и докблоки вместе с кодом под ними | `reviewing-code-comments` | 1 | все |
| `tests` | Проверяет, что тест ловит дефект и не падает от правок, не меняющих поведение | `reviewing-unit-tests` | 1 | `**/tests/**` |
| `dedupe` | Помечает повторы | — | 1 | — |
| `skeptic` | Подтверждает или опровергает находки | `refuting-review-findings` | `"assessed"` | — |

Маска `tests` по умолчанию охватывает только каталоги `tests`. Для других соглашений задайте `paths`, например
`["**/*_test.go"]` или `["**/*.test.ts"]`.

`logic`, `quality`, `skeptic` и свои этапы читают инструкции проекта (`CLAUDE.md`, `AGENTS.md`). Комментарии определяются
по синтаксису языка файла; Markdown, текст и файлы данных этап `comments` пропускает.

### Ключи этапа

| Ключ | Описание | По умолчанию |
|---|---|---|
| `task` | Промпт своего этапа: роль, что проверить, к какой строке привязать находку. Для своего этапа обязателен, для встроенного запрещён. | — |
| `driver` | Маршрут из `drivers`. | корневой `driver` |
| `skills` | `always` — скиллы, которые этап загружает до начала работы. `onDemand` — скиллы, которые агент выбирает сам по их `description`. Добавляются к встроенному скиллу этапа. Один скилл в обоих списках — ошибка. | `{}` |
| `level` | Номер [уровня](drivers.md#уровни) или `"assessed"` — уровень от `assess`. Для `assess` и `threads` — только номер. | свой этап — `"assessed"` |
| `timeout` | Лимит времени этапа вместо общего. | общий `timeout` |
| `allow` | Команды в дополнение к общему `allow`. | `[]` |
| `prompt` | Как общий `prompt`, перекрывает его по ключам. | общий `prompt` |
| `paths` | Маски файлов. Маска с `!` исключает файлы. Без подходящих файлов этап не запускается. Доступен для `logic`, `quality`, `comments`, `tests` и своих этапов. | свой этап — все файлы |

### Свой этап

Имя этапа — `[a-z][a-z0-9-]*`. Находки своего этапа проходят `dedupe` и `skeptic` вместе с остальными.

```json
{
  "stages": {
    "docs": {
      "task": "You review the documentation this merge request changed: does it still match the code.",
      "paths": ["docs/**"],
      "level": 1
    }
  }
}
```

Встроенные промпты написаны на английском. Находки этапы пишут на русском.

## Профили и маршруты

Каждый узел `drivers` имеет имя `[a-z][a-z0-9-]*` и поле `type`. Профиль описывает CLI и учётку, маршрут — выбор между
профилями.

### Профиль

| Ключ | Описание | По умолчанию |
|---|---|---|
| `type` | Тип [драйвера](drivers.md). | обязателен |
| `bin` | Исполняемый файл CLI. | по типу |
| `env` | Переменные окружения профиля. `${VAR}` раскрывается из окружения LLaMer. В переменной [каталога входа](drivers.md) раскрываются `~` и путь от каталога конфига. | `{}` |
| `levels` | Уровни моделей: список `{ "model", "effort" }` от дешёвого к дорогому. | см. [Уровни](drivers.md#уровни) |
| `minRemaining` | Минимальный остаток квоты в процентах. Профиль с меньшим остатком не выбирается. | `0` |

Если в переменной входа не задана `${VAR}`, профиль считается неготовым. Другие переменные с незаданной `${VAR}` этапу не
передаются.

### Выбор профиля: `fallback`, `balance`

| Ключ | Описание | По умолчанию |
|---|---|---|
| `type` | `fallback` — первый доступный кандидат по порядку. `balance` — доступный профиль с наибольшим остатком квоты. | обязателен |
| `candidates` | Имена узлов без повторов и циклов. Кандидатами `balance` могут быть только профили. | обязателен |
| `scope` | `run` — один кандидат на всё ревью, пока он доступен. `stage` — выбор перед каждым этапом. | `"run"` |

`run` сохраняет общий кэш промпта между этапами. Если этап получает отказ `rate_limit`, LLaMer запускает его заново на
следующем кандидате.

### Параллельное ревью: `parallel`

| Ключ | Описание | По умолчанию |
|---|---|---|
| `candidates` | Ветки: профили, `balance` или `fallback`. На каждой ветке работает отдельный экземпляр этапа `<этап>·<ветка>`. | обязателен |
| `require` | `any` — достаточно одной успешной ветки, срыв остальных попадает в `notices`. `all` — нужны все ветки, срыв любой попадает в `gaps`, код выхода `1`. | `"any"` |

`parallel` указывается только в `driver` этапа или корня и не может быть кандидатом другого узла. Для `assess`, `threads`,
`dedupe` и `skeptic` он запрещён: если корневой `driver` — `parallel`, задайте им свой `driver`.

### Готовность

Для `fallback`, `balance` и `parallel` с `require: "any"` достаточно одного готового кандидата, об остальных LLaMer
предупреждает в логе. Для `parallel` с `require: "all"` должны быть готовы все ветки.

## Личные настройки

`.llamer.local.json` рядом с конфигом хранит настройки одного человека. Добавьте его в `.gitignore`. Файл накладывается на
конфиг проекта по JSON Merge Patch (RFC 7396): объекты объединяются по ключам, массивы и значения заменяются, `null`
удаляет ключ. Узел `drivers.<имя>` с ключом `type` заменяет прежний узел целиком.

Замена одного профиля на пул из двух учёток:

```json
{
  "drivers": {
    "claude-1": { "type": "claude", "env": { "CLAUDE_CONFIG_DIR": "~/.claude-1" } },
    "claude-2": { "type": "claude", "env": { "CLAUDE_CONFIG_DIR": "~/.claude-2" } },
    "main": { "type": "balance", "candidates": ["claude-1", "claude-2"] }
  }
}
```

## Полный пример

Учётки двух провайдеров объединены в пулы. Обычные этапы используют первый пул и переходят на второй при исчерпании
лимита. `logic` работает параллельно на обоих и получает больше времени.

```json
{
  "version": 3,
  "driver": "main",
  "skillPaths": ["skills"],
  "allow": ["rg", "nav def", "nav ref"],
  "prompt": {
    "protocol": "`nav` is up and its index is current: its answers need no checking.",
    "plan": "Present a plan before your first search: the questions this stage has to answer, and where each answer comes from — the diff, a file to open, `nav def` for a declaration or `nav ref` for its callers."
  },
  "drivers": {
    "claude-personal": {
      "type": "claude",
      "env": { "CLAUDE_CONFIG_DIR": "~/.claude-personal" },
      "minRemaining": 20
    },
    "claude-ci": {
      "type": "claude",
      "env": { "CLAUDE_CONFIG_DIR": "${CLAUDE_CI_DIR}" }
    },
    "claude-pool": {
      "type": "balance",
      "candidates": ["claude-personal", "claude-ci"]
    },
    "codex-1": {
      "type": "codex",
      "env": { "CODEX_HOME": "${CODEX_HOME_1}" },
      "levels": [
        { "model": "gpt-6.1-terra", "effort": "medium" },
        { "model": "gpt-6.1-terra", "effort": "high" },
        { "model": "gpt-6.2-sol", "effort": "medium" },
        { "model": "gpt-6.2-sol", "effort": "high" },
        { "model": "gpt-6.2-sol", "effort": "xhigh" }
      ]
    },
    "codex-2": {
      "type": "codex",
      "env": { "CODEX_HOME": "${CODEX_HOME_2}" }
    },
    "codex-pool": {
      "type": "balance",
      "candidates": ["codex-1", "codex-2"]
    },
    "main": {
      "type": "fallback",
      "candidates": ["claude-pool", "codex-pool"],
      "scope": "run"
    },
    "dual-strict": {
      "type": "parallel",
      "candidates": ["claude-pool", "codex-pool"],
      "require": "all"
    }
  },
  "stages": {
    "logic": {
      "driver": "dual-strict",
      "timeout": "40m",
      "skills": { "always": ["project-knowledge"], "onDemand": ["developing-backend", "developing-frontend"] }
    },
    "quality": { "driver": "codex-pool", "level": 4 },
    "tests": { "skills": { "always": ["reviewing-tests"] }, "paths": ["**/tests/**", "!tests/e2e/**"] },
    "docs": {
      "task": "You review the documentation this merge request changed: does it still match the code.",
      "driver": "codex-pool",
      "paths": ["docs/**"],
      "level": 1
    }
  }
}
```
