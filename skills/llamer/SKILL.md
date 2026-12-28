---
name: llamer
description: Use when reviewing changes with LLaMer — uncommitted, staged, unpushed, a branch, a commit range or a merge request — or when writing or changing a project's review process, `.llamer/workflows/review.js`.
---

`llamer` runs an agentic review of a set of changes and prints the result as one YAML document on stdout; the log goes to stderr. What to review comes in arguments. The repository root holds `.llamer.json` (which CLIs and accounts run the stages) and `.llamer/workflows/review.js` (the review process: which stages run and what gets published).

| What to review | Arguments |
|---|---|
| uncommitted changes, untracked files included | `--base HEAD --head worktree` |
| staged changes | `--base HEAD --head index` |
| unpushed commits | `--base @{u} --head HEAD` |
| the branch against its target, committed | `--exclude origin/<target> --head HEAD` |
| the branch against its target, with uncommitted | `--exclude origin/<target> --head worktree` |
| a commit | `--base <sha>^ --head <sha>` |
| a range | `--base <from> --head <to>` |
| a merge request, nothing published | `--mr <url> --dry-run` |

- `--exclude` repeats: add `--exclude <shared branch>` for every branch merged into this one whose code passed its own review (`--exclude origin/develop`). Everything reachable from an excluded revision stays out, merges included. It does not combine with `--base`.
- Revisions are taken as they are: `git fetch` the target and shared branches first. A shallow clone fails with no common history.
- `--data <name>=<file>` passes a text the process declares with `new Data("<name>", …)` in `review.js`; an undeclared name fails before the run. The reference process declares `issue`, the task the code was written for. The text is yours to fetch — from the tracker, the MR description, the user: write it to a file outside the tree and pass `--data issue=<file>`. Without it the review has no task to check the implementation against.
- `--preflight` loads the process and checks every declared stage — route, login, level, skills, prompt files — without starting an agent. It prints YAML: `gaps` block the run, `notices` name optional stages that will not run. A missing or broken script and an undeclared `--data` name leave stdout empty: the reason is on stderr, for a script error with file and line.

## Personal config

`.llamer.local.json` next to `.llamer.json` (or next to the `--config` file) is a JSON Merge Patch over it: objects merge, arrays and values replace, `null` removes a key. A `drivers.<name>` node that carries `type` replaces the project's node as a whole. The file stays out of the repository. Only `claude` installed, every stage on it:

```json
{
  "driver": "claude",
  "drivers": {
    "claude": { "type": "claude" },
    "codex-pool": { "type": "claude" }
  }
}
```

`driver` and `level` serve the stages that set none of their own in `review.js`. A stage that calls `setDriver("codex-pool")` keeps that name, so redefine the node under the same name; do this for every route named in `setDriver`. `level` is a rung number up to the top of the shortest ladder `drivers.<name>.levels` among the profiles of the route; a lower number is a cheaper model. To make a personal run cheaper, replace the `levels` of the profile with cheaper models and keep the number of rungs: a stage whose level the ladder lacks is a `level` gap, and the reference process checks `logic` and `skeptic` against five rungs (`topLevel` in `review.js`).

## The result

| Field | What it is |
|---|---|
| `version` | `4` |
| `ok` | `false` — the run broke: `failure.reason`, `failure.detail`, `failure.text`; exit code 1. Reason `script` is an error in `review.js` or a process that ended without `publish` |
| `findings[]` | what the process published: `file`, `line`, `lineEnd`, `deleted` (`true` — old side of the diff), `severity` (`minor`/`major`/`critical`), `text`, `suggestion`, `stage`, `driver` |
| `comments[]` | notes of the process as strings; in the reference process, the risk assessment and the conclusion of `logic` |
| `resolvedThreads[]` | with `--mr`: threads the run would close and why |
| `gaps[]` | what the run did not cover: failed or stopped stages and what the process itself reported, such as unchecked findings. A failed stage makes exit code 1; the rest leave it 0, so read `gaps` on success too |
| `notices[]` | optional stages that failed or stopped; the exit code stays 0 |
| `cost` | `usd`, tokens, duration |
| `limits` | subscription limits per profile, also on failure: `windows` (`five_hour`, `seven_day`) with `usedPercent` and `resetsAt` (unix seconds), `status` `allowed`/`allowed_warning`/`rejected`, `reason`; a profile that reported nothing is absent |
| `stages[]` | `name`, `launched` (`false` — declared, but the process had no reason to run it), `driver`, `model`, `effort`, `ok`, `reason`, `usd`, `resume` |
| `report` | `report.md`, the same for a human |
| `artifacts` | the run directory: prompts, journals, `task.diff`, sessions |

To ask a stage why it did something, run its `resume` command with the question appended in single quotes: `<resume> 'why did you skip src/Order.php?'`.

## The process

`review.js` is a CommonJS module with `async`/`await`; it sees only `require("llamer")` and modules of its own directory. Stages, commands and data are declared at the top level, so that `--preflight` checks them all:

```js
const { Stage, Command, file, integer, text } = require("llamer");

const verdict = new Command("assess", "record the review depth")
  .addOption("level", integer(1, 5), "how deep the review goes")
  .addOption("reason", text(), "what justifies it");

const assess = new Stage("assess").addInstruction(file("prompts/assess.md")).setLevel(1).requireCommand(verdict);
const logic = new Stage("logic").addInstruction(file("prompts/logic.md")).allow("rg", "review finding");

exports.review = async (review) => {
  const assessed = await review.run(assess, (launch) => launch.addDiff(review.diff));
  const { level, reason } = assessed.last(verdict);
  review.comment(reason);
  await review.run(logic, (launch) => launch.addDiff(review.diff).setLevel(level));
  review.publish(review.findings());
};
```

- A stage gets only what the script hands it: the diff, threads, findings and data all come through `launch`.
- A stage returns data only through `review` calls. A writing command (`review finding`, a declared `Command`) needs `allow` or `requireCommand`.
- `publish` is called exactly once, with an empty list when there is nothing to say.
- `last` and `all` throw on a failed stage; check `result.failed` where the process can go on without it.
- Every stage needs a level before the run, its own or `level` of `.llamer.json`, even when the script sets one at launch.

Before changing a process, read the full SDK — every method, the fields of the diff, threads and findings, waves, failures — in [docs/workflow.md](https://github.com/hakastein/llamer/blob/main/docs/workflow.md). A process to copy from: [examples/review](https://github.com/hakastein/llamer/tree/main/examples/review). A `.llamer.json` of version 3 is converted by [docs/migration-v4.md](https://github.com/hakastein/llamer/blob/main/docs/migration-v4.md).
