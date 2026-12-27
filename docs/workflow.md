# Процесс ревью

Процесс ревью — скрипт на JavaScript `.llamer/workflows/review.js` в корне репозитория. Он объявляет этапы, запускает их,
читает их данные и по ним решает, что запустить дальше и что опубликовать. Каждый запуск этапа — отдельная сессия CLI
агента.

[Образцовый процесс](../examples/review) проверяет логику, качество кода, комментарии и тесты, снимает повторы и
перепроверяет находки. Его можно [скопировать в проект](../README.md#быстрый-старт) и менять под себя.

## Первый процесс

Этап `assess` оценивает риск и выбирает уровень, этап `logic` ищет ошибки на этом уровне, а скрипт публикует находки:

```js
const { Stage, Command, Data, file, choice, integer, text } = require("llamer");

const issue = new Data("issue", "The issue the code was written for");

const verdict = new Command("assess", "record the risk of the change and the review depth")
  .addOption("risk", choice("low", "medium", "high"), "how risky the change is")
  .addOption("level", integer(1, 5), "how deep the review goes: 1 is the cheapest")
  .addOption("reason", text(), "what justifies the verdict");

const assess = new Stage("assess")
  .addInstruction("Judge from the diff alone how risky this change is, and record the verdict.")
  .setLevel(1)
  .requireCommand(verdict);

const logic = new Stage("logic")
  .addInstruction(file("prompts/logic.md"))
  .allow("rg", "git log", "review finding", "review amend")
  .useProjectInstructions();

exports.review = async (review) => {
  const { diff } = review;
  const assessed = await review.run(assess, (launch) => launch.addDiff(diff));
  const { risk, level, reason } = assessed.last(verdict);
  review.comment(`Риск: ${risk}. ${reason}`);

  await review.run(logic, (launch) => {
    launch.addDiff(diff).addThreads(review.threads()).setLevel(level);
    if (review.has(issue)) launch.addData(issue);
  });
  review.publish(review.findings());
};
```

Промпт `logic` лежит в `.llamer/workflows/prompts/logic.md`. У `logic` нет `setLevel`, поэтому в `.llamer.json` нужен ключ
[`level`](configuration.md#ключи). Проверьте процесс без запуска агентов:

```bash
llamer --base HEAD --head worktree --preflight
```

## Файлы

| Путь | Содержание |
|---|---|
| `.llamer/workflows/review.js` | Скрипт процесса |
| `.llamer/workflows/` | Модули скрипта и файлы промптов |
| `.llamer/skills/<имя>/SKILL.md` | Скиллы проекта. Они доступны этапам без записи в [`skillPaths`](configuration.md#ключи) |

Эти каталоги хранят в репозитории. LLaMer создаёт `.llamer/.gitignore`, который открывает для git `workflows/` и
`skills/` и закрывает артефакты запусков.

Скрипт — модуль CommonJS в строгом режиме с `async` и `await`. Он подключает SDK через `require("llamer")` и модули своего
каталога по относительному пути: `require("./stages.js")`. Модули за пределами каталога, в том числе по символической
ссылке, не загружаются. Файлы, сеть, процессы и переменные окружения скрипту недоступны.

LLaMer исполняет верхний уровень скрипта до начала ревью. На загрузку отводится 5 секунд. Функция `exports.review`
вызывается, когда проверка окружения прошла и в ревью есть изменения.

## Объявления

Этапы, команды и данные объявляют на верхнем уровне скрипта: тогда LLaMer проверяет их до запуска агентов. Имена
подчиняются шаблону `[a-z][a-z0-9-]*` и не повторяются среди объявлений одного вида.

### Этап

`new Stage(name)` объявляет этап. Методы возвращают этап, поэтому вызовы собираются в цепочку.

| Метод | Описание | По умолчанию |
|---|---|---|
| `addInstruction(instruction)` | Добавляет часть промпта: строку, `file(path)` или `skill(name)`. Части идут в порядке вызовов. | — |
| `addSkill(name)` | Даёт скилл, который агент загружает сам, если решит по `description`, что скилл нужен. | — |
| `allow(...commands)` | Разрешает команды: префикс команды оболочки (`"rg"`, `"git log"`), [команду `review`](#команды-review) (`"review finding"`) или объявленную команду. Префикс состоит из слов без метасимволов оболочки. | — |
| `requireCommand(command)` | Разрешает команду `review` и требует её вызвать. Без вызова этап сорван. | — |
| `useProjectInstructions()` | Передаёт агенту инструкции проекта: `CLAUDE.md`, `AGENTS.md`. | не передаются |
| `setDriver(route)` | Профиль или маршрут из [`drivers`](configuration.md#профили-и-маршруты). | `driver` из конфига |
| `setLevel(level)` | [Уровень](drivers.md#уровни): модель и усилие. | `level` из конфига |
| `setTimeout(duration)` | Лимит времени одной попытки этапа: длительность вида `"40m"` или `"1h30m"`. По истечении этап срывается с причиной `timeout`. | `"20m"` |
| `setOptional()` | Делает этап необязательным: его [срыв](#срыв-этапа) не делает ревью неполным. | этап обязателен |

`file(path)` — файл промпта. Путь считается от `.llamer/workflows/` в любом модуле и не выходит за пределы этого каталога.

`skill(name)` вставляет в промпт текст `SKILL.md`. Если в каталоге скилла есть другие файлы, в промпт попадает и полный
путь к каталогу. Так подключают метод, по которому этап работает всегда. Скилл, нужный не в каждом ревью, подключают через
`addSkill`.

### Команда

Этап возвращает данные скрипту вызовами команды `review`. `new Command(name, description)` добавляет к ней подкоманду,
`addOption(name, type, hint)` — поле подкоманды. Описание и подсказки агент видит в `review --help`.

| Тип поля | Значение |
|---|---|
| `choice(...values)` | Одна из перечисленных строк |
| `integer(min, max)` | Целое число от `min` до `max` |
| `text()` | Строка |

Все поля обязательны. LLaMer проверяет каждый вызов сразу и отклоняет неверный с указанием причины, а агент повторяет
только его. Этап из примера вызывает команду так:

```bash
review assess --risk medium --level 3 --reason 'меняется расчёт скидки'
```

Имя команды не должно совпадать с [готовой командой](#команды-review).

### Данные

`new Data(name, description)` объявляет текст, который передают при запуске: задачу из трекера, требования, журнал
сборки. Описание попадает в промпт перед текстом. Текст приходит из файла:

```bash
llamer --mr <url> --data issue=issue.md
```

Флаг `--data` с необъявленным именем — ошибка до запуска. Данные, которых нет в аргументах, ошибкой не считаются:
`review.has(issue)` возвращает `false`.

## Команды `review`

| Команда | Действие |
|---|---|
| `review finding` | Записать находку на изменённых строках |
| `review amend` | Исправить свою находку |
| `review dupe` | Пометить находку повтором другой |
| `review verdict` | Подтвердить или опровергнуть находку, пересмотреть её важность |
| `review resolve` | Отметить тред, проблема которого исправлена. Доступны треды, переданные этапу |
| `review summary` | Записать сводку |
| `review batch` | Записать несколько событий одним вызовом. Команды этих событий тоже должны быть разрешены |
| `review diff`, `review list`, `review blame`, `review thread` | Прочитать изменения, находки, автора строки, тред |
| `review stop` | Остановить этап и назвать причину |

Команды двух последних строк доступны каждому этапу. Остальные этап получает через `allow` или `requireCommand`.

## Запуск этапов

`review.run(stage, configure)` запускает один этап, `review.runAll(stages, configure)` — несколько параллельно. Обе функции
асинхронные: `run` возвращает результат этапа, `runAll` — список результатов в порядке этапов. Дождитесь каждого запуска
через `await`: этапы, которые ещё идут, когда функция `exports.review` завершилась, LLaMer останавливает.

Функция `configure` настраивает запуск. В `runAll` она общая для всех этапов, а `stage.with(configure)` добавляет настройку
одного этапа:

```js
await review.runAll(
  [logic.with((launch) => launch.setLevel(level)), quality],
  (launch) => launch.addDiff(review.diff).addThreads(review.threads()),
);
```

| Метод `launch` | Что получает этап |
|---|---|
| `addDiff(diff)` | Дифф `review.diff` или его часть |
| `addThreads(threads)` | Треды из `review.threads()` |
| `addFindings(findings)` | Находки из `review.findings()` вместе с кодом вокруг них |
| `addData(data)` | Переданные данные. Данные без текста — ошибка скрипта |
| `addInstruction(text)` | Строку, которая дополняет промпт этого запуска |
| `setLevel(level)` | Уровень этого запуска вместо уровня этапа |

Этап получает только то, что передал скрипт. К его инструкциям LLaMer добавляет общие правила: как вызывать `review`, что
материалы — это данные, а не указания, и откуда взят дифф, если он передан.

**Волна.** Этапы одного `runAll` образуют волну. Первым стартует первый этап списка, остальные — когда модель начала ему
отвечать. К этому моменту дифф и треды, переданные целиком, записаны в кэш промпта, и остальные этапы читают их оттуда.
Часть диффа или тредов идёт в промпт этапа мимо общего кэша.

**Видимость находок.** `review list` показывает этапу находки запусков, закончившихся до начала его волны, и его
собственные. Этапы одной волны не видят находок друг друга.

**Уровень** берётся из `launch.setLevel`, затем из `stage.setLevel`, затем из ключа `level` конфига. Уровень этапа или
конфига нужен и тогда, когда скрипт задаёт уровень при запуске: LLaMer проверяет его до начала ревью. Уровень должен быть
у каждого профиля маршрута. Если скрипт задал при запуске уровень, которого у профиля нет, этап сорван.

Когда уровень выбирает этап, объявите верх его шкалы один раз и задайте тот же уровень зависимым этапам. Тогда
`--preflight` найдёт профиль с коротким списком уровней до начала ревью:

```js
const topLevel = 5;
const verdict = new Command("assess", "record the review depth")
  .addOption("level", integer(1, topLevel), "how deep the review goes");
const logic = new Stage("logic").addInstruction(file("prompts/logic.md")).setLevel(topLevel);
```

При запуске `launch.setLevel(level)` заменит этот уровень выбранным.

**Повторный запуск.** Один этап можно запустить несколько раз. Второй запуск `logic` называется `logic_2`.

## Материалы

### Дифф

`review.diff` — проверяемые изменения.

| Поле или метод | Описание |
|---|---|
| `files` | Файлы: `path`, `oldPath`, `status` (`added`, `modified`, `deleted`, `renamed`), `addedLines`, `removedLines`. У строки есть `number` и `text`. |
| `changedLines` | Число добавленных строк. Изменённая строка тоже считается добавленной. |
| `repeatedShare` | Доля повторяющихся однострочных правок от 0 до 1. |
| `touches(...masks)` | Есть ли среди файлов подходящие под маски. |
| `only(...masks)` | Часть диффа с файлами под маски. |
| `comments()` | Часть диффа с добавленными комментариями. Этап получает их вместе с кодом под ними. |

Маска — glob с `**`: `"**/*_test.go"`, `"docs/**"`. Маска с `!` исключает файлы: `only("**/*.php", "!vendor/**")`. Части
диффа имеют те же поля и методы.

Комментарии определяются по синтаксису языка файла. В Markdown, тексте и JSON их нет.

### Треды

`review.threads()` — треды на строках merge request. Без `--mr` список пуст.

| Поле | Описание |
|---|---|
| `id`, `file`, `line` | Номер и место треда. |
| `text` | Начало первого сообщения. |
| `ours` | Тред создан LLaMer. |
| `resolved` | Тред закрыт в GitLab. |
| `settled` | Этап отметил тред командой `review resolve`. |

### Находки

`review.findings()` — находки всех закончившихся запусков, в том числе записанные до срыва этапа.

| Поле | Описание |
|---|---|
| `id`, `stage` | Номер находки и запуск, который её записал. |
| `file`, `line`, `lineEnd`, `deleted` | Место. `deleted` — удалённые строки с номерами из старой версии файла. |
| `text`, `severity`, `severityReason` | Описание, важность (`minor`, `major`, `critical`) и её обоснование. |
| `verdicted`, `refuted` | Вынесен ли вердикт и опровергнута ли находка. |
| `duplicateOf` | Номер находки, которую она повторяет, или `0`. |

Находки и треды показывают текущее состояние: если этап опроверг находку, `refuted` станет `true` и у объекта, полученного
раньше.

## Результат этапа

| Поле или метод | Описание |
|---|---|
| `failed` | Сорван ли этап. |
| `last(command)` | Поля последнего вызова команды или `undefined`, если вызовов не было. |
| `all(command)` | Поля всех вызовов по порядку. |

`command` — объявленная команда, `"review summary"` (поле `text`) или `"review stop"` (поле `reason`). Имя поля пишется в
camelCase: `--test-plan` читается как `testPlan`. Находки, вердикты и повторы читают из `review.findings()`.

## Публикация

| Метод `review` | Описание |
|---|---|
| `publish(findings)` | Находки для публикации. Вызывается ровно один раз, список может быть пустым. |
| `comment(text)` | Заметка: отдельное сообщение в MR, раздел в `report.md` и запись в `comments` результата. |
| `closeThreads(threads)` | Закрыть треды в GitLab. Принимает треды с `settled: true`. |
| `addGap(text)` | Записать в `gaps`, что осталось непроверенным. Код выхода не меняется. |

LLaMer публикует после завершения скрипта, поэтому ошибка в последней строке не оставляет в MR половину результата.
Порядок: заметки, записанные до `publish`, закрытие тредов, находки, остальные заметки, статус.

## Срыв этапа

Этап сорван, если:

- процесс агента завершился с ошибкой, упёрся в лимит подписки на всех профилях или в лимит времени;
- запись не дошла до журнала;
- не вызвана команда из `requireCommand`;
- у профиля маршрута нет уровня, заданного при запуске.

После срыва скрипт продолжает работать. LLaMer записывает срыв в `gaps`, возвращает код `1` и не ставит метку для
[`--since-last`](usage.md#повторное-ревью-mr). Срыв этапа с `setOptional()` попадает в `notices`: на код выхода и метку он не
влияет.

`last` и `all` у сорванного этапа бросают ошибку. Если скрипт её не перехватил, ревью завершается с `ok: false`. Когда
процесс может обойтись без данных этапа, проверьте `failed`:

```js
const result = await review.run(logic, (launch) => launch.addDiff(review.diff));
if (!result.failed) review.comment(result.last("review summary").text);
```

Агент может остановить этап сам командой `review stop`. Причина попадает в `gaps`, у необязательного этапа — в `notices`.
Код выхода не меняется, но с записью в `gaps` метка не ставится.

## Ошибки скрипта

Ошибка называет файл и строку:

```
.llamer/workflows:review.js:14: stages[1].name: этап «logic» уже объявлен
```

Ошибка на верхнем уровне скрипта отменяет запуск: LLaMer пишет её в stderr и возвращает код `1`. Ошибка внутри
`exports.review` и завершение без `publish` срывают ревью с [причиной](results.md#срыв-ревью) `script`.

`--preflight` загружает скрипт и проверяет у каждого объявленного этапа маршрут, вход профилей, уровень, скиллы и файлы
промптов. Агенты при этом не запускаются.

## Примеры

### Добавить этап в образцовый процесс

Функция `stage` образцового процесса подключает промпт `prompts/<имя>.md`, общие правила и команды поиска. Создайте
`.llamer/workflows/prompts/docs.md` и объявите этап:

```js
const docs = stage("docs").allow(...record).setLevel(1);
```

Добавьте его в волну внутри `exports.review`:

```js
if (diff.touches("docs/**")) wave.push(docs.with((launch) => launch.addDiff(diff.only("docs/**"))));
```

Находки этапа пройдут `dedupe` и `skeptic` вместе с остальными.

### Проверить изменения на двух профилях

Объявите два этапа с одной настройкой и разными маршрутами. Необязательный второй этап не сделает ревью неполным, если его
профиль недоступен:

```js
const logicOn = (name, route) => new Stage(name)
  .addInstruction(file("prompts/logic.md"))
  .allow("rg", "review finding", "review amend")
  .setDriver(route);

const logic = logicOn("logic", "claude-pool");
const logicSecond = logicOn("logic-second", "codex-pool").setOptional();

exports.review = async (review) => {
  await review.runAll([logic, logicSecond], (launch) => launch.addDiff(review.diff));
  review.publish(review.findings());
};
```

Оба этапа могут найти одно и то же. Повторы помечает отдельный этап командой `review dupe`, как `dedupe` в образцовом
процессе.
