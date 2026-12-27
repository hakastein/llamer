const { Stage, Command, Data, file, skill, choice, integer, text } = require("llamer");

const issue = new Data("issue", "The issue from the tracker the code was written for, set before the code existed");

// Верх шкалы assess. Ставим его уровнем logic и skeptic, чтобы --preflight нашёл профиль, у которого такого уровня нет.
const topLevel = 5;
const verdict = new Command("assess", "record the verdict on the request: nature, risk and review depth")
  .addOption("nature", choice("mechanical", "behavioral"), "does behaviour change")
  .addOption("risk", choice("low", "medium", "high"), "the same assessment in three steps")
  .addOption("level", integer(1, topLevel), `how deep the review goes: 1 (cheapest) to ${topLevel} (priciest)`)
  .addOption("reason", text(), "what justifies the verdicts");

const rules = file("prompts/rules.md");
const tools = ["rg", "git log", "git show"];
const record = ["review finding", "review amend", "review batch"];
const stage = (name, ...instructions) => {
  const made = new Stage(name).addInstruction(file(`prompts/${name}.md`)).addInstruction(rules).allow(...tools);
  for (const instruction of instructions) made.addInstruction(instruction);
  return made;
};

const assess = stage("assess", skill("assessing-review-scope")).setLevel(1).requireCommand(verdict);
const threads = stage("threads").allow("review resolve", "review batch").setLevel(1);
const logic = stage("logic", skill("reviewing-business-logic"))
  .allow(...record).requireCommand("review summary").useProjectInstructions().setLevel(topLevel);
const quality = stage("quality", skill("reviewing-code-quality")).allow(...record).useProjectInstructions().setLevel(2);
const comments = stage("comments", skill("reviewing-code-comments")).allow(...record).setLevel(1);
const tests = stage("tests", skill("reviewing-unit-tests")).allow(...record).setLevel(1);
const dedupe = stage("dedupe").allow("review dupe", "review batch").setLevel(1);
const skeptic = stage("skeptic", skill("refuting-review-findings"))
  .allow("review verdict", "review batch").useProjectInstructions().setLevel(topLevel);

exports.review = async (review) => {
  const { diff } = review;
  const withRequest = (launch) => launch.addDiff(diff).addThreads(review.threads());
  const withIssue = (launch) => { withRequest(launch); if (review.has(issue)) launch.addData(issue); };

  const opening = [assess.with((launch) => {
    withIssue(launch);
    launch.addInstruction(`Files: ${diff.files.length}, changed lines: ${diff.changedLines}, ` +
      `share of repeated hunks: ${diff.repeatedShare}, tests changed: ${diff.touches("**/tests/**")}.`);
  })];
  const open = review.threads().filter((t) => t.ours && !t.resolved);
  if (open.length > 0) opening.push(threads.with((launch) => launch.addDiff(diff).addThreads(open)));
  const [assessed] = await review.runAll(opening);
  const { nature, risk, level, reason } = assessed.last(verdict);
  review.comment(`**Оценка перед разбором**\n\nПрирода: ${nature}, риск: ${risk}, уровень ${level}. ${reason}`);

  const wave = [logic.with((launch) => { withIssue(launch); launch.setLevel(level); }), quality.with(withRequest)];
  const added = diff.comments();
  if (added.files.length > 0) wave.push(comments.with((launch) => launch.addDiff(added)));
  if (diff.touches("**/tests/**")) wave.push(tests.with((launch) => {
    withIssue(launch);
    launch.addInstruction(`Review the cases of these files:\n${diff.only("**/tests/**").files.map((f) => `- ${f.path}`).join("\n")}`);
  }));
  const [logicResult] = await review.runAll(wave);

  if (review.findings().length > 1) await review.run(dedupe, (launch) => launch.addFindings(review.findings()));
  const kept = review.findings().filter((f) => !f.duplicateOf);
  if (kept.length > 0) {
    await review.run(skeptic, (launch) => { withIssue(launch); launch.setLevel(level).addFindings(kept); });
  }
  const unchecked = kept.filter((f) => !f.verdicted);
  if (unchecked.length > 0) review.addGap(`скептик не проверил: ${unchecked.map((f) => `#${f.id}`).join(", ")}`);

  review.closeThreads(review.threads().filter((t) => t.settled));
  review.publish(kept.filter((f) => !f.refuted));
  if (!logicResult.failed) review.comment(logicResult.last("review summary").text);
};
