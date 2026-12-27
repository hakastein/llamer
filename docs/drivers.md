# Драйверы

Драйвер запускает CLI агента, ограничивает его доступ, передаёт скиллы и собирает расход. LLaMer использует драйверы
библиотеки [smith](https://github.com/hakastein/smith).

| Тип | CLI | Исполняемый файл | Вход | Каталог входа |
|---|---|---|---|---|
| `claude` | Claude Code | `claude` | `claude /login`, `CLAUDE_CODE_OAUTH_TOKEN`, `ANTHROPIC_API_KEY` или `ANTHROPIC_AUTH_TOKEN` | `CLAUDE_CONFIG_DIR` |
| `codex` | Codex | `codex` | `codex login`, `CODEX_API_KEY` или `OPENAI_API_KEY` | `CODEX_HOME` |
| `antigravity` | Antigravity CLI | `agy` | `agy login` | `HOME` |

## Уровни

Уровень — это пара «модель и усилие». Уровни пронумерованы от дешёвого к дорогому. Список `levels` в профиле целиком
заменяет уровни по умолчанию:

| Уровень | `claude` | `codex` | `antigravity` |
|---|---|---|---|
| 1 | `claude-sonnet-5-5` / medium | `gpt-6.2-sol` / medium | `gemini-4-neon` / medium |
| 2 | `claude-sonnet-5-5` / high | `gpt-6.2-sol` / high | `gemini-4-neon` / high |
| 3 | `claude-opus-5-5` / low | `gpt-6.2-sol` / xhigh | `gemini-4-neon` / xhigh |
| 4 | `claude-opus-5-5` / medium | `gpt-6.2-sol` / max | `gemini-4-carbon` / medium |
| 5 | `claude-opus-5-5` / high | `gpt-6.2-sol` / ultra | `gemini-4-carbon` / high |

Уровень этапа задаёт скрипт: при объявлении через [`stage.setLevel`](workflow.md#этап) или при запуске через
[`launch.setLevel`](workflow.md#запуск-этапов). Этап без своего уровня берёт [`level`](configuration.md#ключи) из конфига. На
маршруте из нескольких профилей уровень должен быть у каждого, поэтому доступны номера в пределах самого короткого списка.

[Образцовый процесс](../examples/review) рассчитан на пять уровней. Если в вашем профиле их другое число, исправьте
константу `topLevel` в `review.js`.

## Доступ и изоляция

Во всех драйверах запись файлов, веб и MCP запрещены. Из команд разрешены `review` и команды, которые этап получил через
[`allow`](workflow.md#этап). Этап видит только свои скиллы: встроенные скиллы CLI и скиллы проверяемого дерева
выключены.

### `claude`

- Запуск: `claude -p --output-format stream-json --permission-mode dontAsk` со списком `--allowedTools`.
- Конфигурация: временный `CLAUDE_CONFIG_DIR` с копией `~/.claude/.credentials.json`. Каталог, заданный в
  `CLAUDE_CONFIG_DIR`, используется без копирования вместе с его настройками.
- Из настроек проекта читается `.claude/` дерева (`--setting-sources project`).
- Цена и лимиты подписки приходят в потоке CLI.

### `codex`

- Запуск: `codex exec --json --sandbox read-only`. Команды `review` и `allow` разрешены правилами `prefix_rule`.
- Конфигурация: временные `HOME` и `CODEX_HOME` на каждый этап с копией `auth.json`.
- Команды выполняются через `bash -c` без login-шелла, потому что `/etc/profile` может изменить `PATH`.
- Цена считается по справочнику `prices` и расходу каждого запроса из журнала сессии. Лимиты подписки берутся оттуда же.

### `antigravity`

- Запуск: `agy acp` по [Agent Client Protocol](https://agentclientprotocol.com). Разрешены `review`, команды `allow` и их
  цепочки через `&&`, `||` и `|` без подстановок и перенаправлений.
- Конфигурация: временный `HOME` на каждый этап с копией `~/.gemini/antigravity-cli/antigravity-oauth-token`.
- Цена считается по справочнику `prices` и расходу хода. Повышенный тариф для длинного промпта не учитывается: `agy`
  сообщает расход за ход целиком.
- Лимиты подписки читаются командой `agy usage --json`.
