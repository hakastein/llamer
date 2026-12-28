# GitLab CI

LLaMer публикует в merge request:

- заметки, которые записал [скрипт процесса](workflow.md#публикация);
- треды с находками на строках диффа, с кнопкой применения правки, если этап её предложил;
- статус со списком проверенных файлов и расходом по этапам.

Скрипт решает, какие треды LLaMer закрыть. [Образцовый процесс](../examples/review) публикует оценку риска и сводку, а при
следующем ревью закрывает треды, проблема которых исправлена.

## Пример джобы

```yaml
ai-review:
  stage: test
  image: node:24
  timeout: 2h
  allow_failure: true
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event" && $CI_MERGE_REQUEST_SOURCE_PROJECT_ID == $CI_PROJECT_ID
  variables:
    GIT_DEPTH: "0"
    LLAMER_VERSION: v0.12.0
  before_script:
    - npm install -g @anthropic-ai/claude-code
    - curl -fLo /usr/local/bin/llamer "https://github.com/hakastein/llamer/releases/download/$LLAMER_VERSION/llamer-linux-amd64"
    - chmod +x /usr/local/bin/llamer
    - git fetch origin "+refs/heads/$CI_MERGE_REQUEST_TARGET_BRANCH_NAME:refs/remotes/origin/$CI_MERGE_REQUEST_TARGET_BRANCH_NAME"
  script:
    - llamer --mr "$CI_MERGE_REQUEST_PROJECT_PATH!$CI_MERGE_REQUEST_IID" --publish gitlab --since-last
  artifacts:
    when: always
    expire_in: 1 week
    paths:
      - .llamer/
```

`LLAMER_VERSION` закрепляет версию бинарника: конфиг и скрипт процесса написаны под неё. Для постоянного использования
соберите образ с закреплёнными версиями `llamer` и CLI агента.

## Переменные

| Переменная | Значение |
|---|---|
| `GITLAB_TOKEN` | Токен проекта или группы со scope `api` и ролью не ниже Developer. `CI_JOB_TOKEN` не подходит: у него нет доступа к обсуждениям MR. |
| `ANTHROPIC_API_KEY` или `CLAUDE_CODE_OAUTH_TOKEN` | Вход Claude Code. Для других CLI — см. [драйверы](drivers.md). |

Задайте обе как masked-переменные. Адрес GitLab LLaMer берёт из `CI_SERVER_URL`.

## Требования

- **Полная история.** `GIT_DEPTH: "0"` отключает неглубокий клон: база ревью вычисляется по истории.
- **Целевая ветка.** В пайплайне MR клонируется только ref самого MR, поэтому целевую ветку нужно загрузить
  отдельно. Так же загрузите
  каждую ветку, указанную в `--exclude`.
- **Таймаут.** Время ревью складывается из [волн](workflow.md#запуск-этапов), которые скрипт запускает одну за другой. В
  образцовом процессе их четыре: оценка, разбор, `dedupe`, `skeptic`. Попытка этапа длится не дольше его
  [`setTimeout`](workflow.md#этап), по умолчанию 20 минут. При переключении профиля по лимиту подписки этап начинается
  заново, и время увеличивается.
- **Доверенный код.** Условие в `rules` исключает merge request из форков: конфиг LLaMer, скрипт процесса и
  настройки агента в проверяемой ветке определяют, какие команды запускаются.

## Общие ветки

Если в рабочие ветки вливают другие ветки, код которых проходит собственное ревью, исключите их:

```bash
llamer --mr "$CI_MERGE_REQUEST_PROJECT_PATH!$CI_MERGE_REQUEST_IID" --exclude origin/develop --publish gitlab
```

## Текст задачи

LLaMer сам не обращается к задачнику. Скачайте текст задачи в джобе и передайте файл через `--data`:

```yaml
  script:
    - |
      set --
      key=$(printf '%s\n' "$CI_MERGE_REQUEST_SOURCE_BRANCH_NAME" "$CI_MERGE_REQUEST_TITLE" | grep -oE '[A-Z]+-[0-9]+' | head -n 1 || true)
      if [ -n "$key" ] && curl -fsS -m 30 -H "Authorization: Bearer $TRACKER_TOKEN" -o /tmp/issue.json "$TRACKER_URL/issues/$key"; then
        jq -r '.title, .description // empty' /tmp/issue.json > /tmp/issue.md && set -- --data issue=/tmp/issue.md
      fi
      llamer --mr "$CI_MERGE_REQUEST_PROJECT_PATH!$CI_MERGE_REQUEST_IID" --publish gitlab --since-last "$@"
```

Адрес запроса, заголовок и поля JSON замените на формат API своего задачника. В образе нужен `jq`. Если ключа нет или
запрос не удался, ревью выполняется без текста задачи. Имя `issue` [объявляет скрипт](workflow.md#данные), в образцовом
процессе оно уже есть.

## Артефакты

`.llamer/` содержит промпты, журналы и сессии этапов с фрагментами кода проекта. LLaMer вымарывает из них известные ему
значения секретов, [с ограничениями](architecture.md#секреты). Ограничьте доступ к артефактам джобы.
