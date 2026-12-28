# Переход на конфиг версии 4

В версии 4 ревью описывает [скрипт процесса](workflow.md), а `.llamer.json` хранит профили, маршруты, уровень по умолчанию,
пути скиллов и цены. Конфиг версии 3 LLaMer отклоняет.

## Порядок перехода

1. Скопируйте образцовый процесс. Он повторяет встроенные этапы версии 3. Команду выполните в корне репозитория:

   ```bash
   curl -fL https://github.com/hakastein/llamer/archive/refs/heads/main.tar.gz |
     tar -xzf - --strip-components=3 llamer-main/examples/review/.llamer
   ```

2. Перенесите ключи `.llamer.json` и `.llamer.local.json` по [таблице](#ключи-конфига). Если в `.llamer.local.json` есть
   `version`, исправьте и её.
3. Уберите `.llamer/` из `.gitignore` проекта и добавьте в git `.llamer/workflows/` и `.llamer/skills/`. Артефакты запусков
   закрывает файл `.llamer/.gitignore`, который создаёт LLaMer. Строку `.llamer.local.json` оставьте.
4. Замените [флаг `--task`](#запуск) в скриптах и джобах.
5. Обновите программы, которые читают [результат](#результат).
6. Проверьте процесс: `llamer --base HEAD --head worktree --preflight`.

## Ключи конфига

Правый столбец описывает `.llamer/workflows/review.js`, если не назван другой файл.

| Версия 3 | Версия 4 |
|---|---|
| `"version": 3` | `"version": 4` |
| `driver`, `skillPaths`, `prices` | Те же ключи `.llamer.json` |
| `drivers` с типами `claude`, `codex`, `antigravity`, `fallback`, `balance` | Тот же ключ `.llamer.json` |
| `drivers` с типом `parallel` | [Два этапа](#маршрут-parallel) с разными `setDriver` |
| `allow` | Список `tools` в образцовом процессе, у отдельного этапа — `stage.allow("rg")` |
| `prompt.protocol`, `prompt.plan` | Файл `prompts/rules.md` |
| `timeout` | `stage.setTimeout("30m")` у каждого этапа. По умолчанию — `20m` |
| `stages.<имя>` встроенного этапа | Объявление этого этапа |
| `stages.<имя>` своего этапа | [Новый этап](workflow.md#добавить-этап-в-образцовый-процесс) |
| `stages.<имя>.task` | Файл `prompts/<имя>.md` и `stage.addInstruction(file("prompts/<имя>.md"))` |
| `stages.<имя>.driver` | `stage.setDriver("codex-pool")` |
| `stages.<имя>.skills.always` | `stage.addInstruction(skill("project-knowledge"))` |
| `stages.<имя>.skills.onDemand` | `stage.addSkill("developing-backend")` |
| `stages.<имя>.level` с номером | `stage.setLevel(2)` |
| `"level": "assessed"` | `launch.setLevel(level)` при запуске, где `level` — поле вердикта `assess`. При объявлении задайте верхний уровень шкалы, `stage.setLevel(topLevel)`: по нему LLaMer проверит профили до запуска |
| `stages.<имя>.timeout` | `stage.setTimeout("40m")` |
| `stages.<имя>.allow` | `stage.allow("nav def")` |
| `stages.<имя>.prompt` | `stage.addInstruction("…")` или отдельный файл вместо `prompts/rules.md` |
| `stages.<имя>.paths` | Условие запуска `if (diff.touches("**/*_test.go"))`. Только эти файлы передаёт `launch.addDiff(diff.only("**/*_test.go"))` |

Если у профилей свои `levels`, исправьте в образцовом процессе константу `topLevel`: это верхний уровень, который может
выбрать `assess`. Она равна числу уровней в самом коротком списке `levels` на маршрутах этапов, которые получают уровень от
`assess`: `logic` и `skeptic`. Если у профиля уровней меньше, `--preflight` возвращает запись `level` в `gaps`.

У всех этапов образцового процесса есть `setLevel`. Ключ `level` в `.llamer.json` нужен этапам, которые вы добавите без
него.

Встроенные скиллы версии 3 лежат в `.llamer/skills/` и правятся как файлы проекта. Скилл с тем же именем в каталоге из
`skillPaths` — ошибка, поэтому оставьте один из двух.

## Маршрут `parallel`

Этап, который шёл по маршруту `parallel`, становится двумя этапами с одними инструкциями:

```js
const logicOn = (name, route) => new Stage(name)
  .addInstruction(file("prompts/logic.md"))
  .addInstruction(rules)
  .addInstruction(skill("reviewing-business-logic"))
  .allow(...tools, ...record)
  .requireCommand("review summary")
  .useProjectInstructions()
  .setLevel(topLevel)
  .setDriver(route);

const logic = logicOn("logic", "claude-pool");
const logicSecond = logicOn("logic-second", "codex-pool").setOptional();
```

Запустите оба в одной волне:

```js
const deep = (launch) => { withIssue(launch); launch.setLevel(level); };
const wave = [logic.with(deep), logicSecond.with(deep), quality.with(withRequest)];
```

При `"require": "any"` второй этап объявляют с `setOptional()`: его срыв попадает в `notices`. Первый этап обязателен, и его
срыв попадает в `gaps`. При `"require": "all"` обязательны оба этапа, поэтому `setOptional()` не нужен.

## Запуск

| Версия 3 | Версия 4 |
|---|---|
| `--task issue.md` | `--data issue=issue.md`. Скрипт объявляет данные: `new Data("issue", "The issue the code was written for")` |

## Результат

| Версия 3 | Версия 4 |
|---|---|
| `version: 3` | `version: 4` |
| `assessment` | `comments`: текст, который скрипт передал в `review.comment` |
| `summaries` | `comments` |
| `stages[]` только с запущенными этапами | `stages[]` со всеми объявленными. У запущенных `launched: true`, у остальных `launched: false` |
| `stage: logic·claude-pool` | Имя этапа из скрипта: `logic`, `logic-second` |
| Вторая попытка этапа `logic-2` | `logic_attempt2` |
| Срывы веток `parallel` в `notices` | Срывы этапов с `setOptional()` в `notices` |
| `failure.reason` | Добавлена причина `script`: ошибка скрипта или завершение без `publish` |
| Каталог `journal-attempts/` | Записи всех попыток лежат в `journal/` |
