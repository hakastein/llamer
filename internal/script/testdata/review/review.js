const { Stage, Command, Data, text } = require("llamer");

const verdict = new Command("assess", "record the verdict").addOption("reason", text(), "why");
const issue = new Data("issue", "The issue");
const logic = new Stage("logic").allow(verdict);
const tests = new Stage("tests");
const skeptic = new Stage("skeptic");

exports.review = async (review) => {
  const { diff } = review;
  const [logicResult, testsResult] = await review.runAll(
    [logic.with((launch) => launch.setLevel(3).addThreads(review.threads()).addInstruction("Своё.")), tests],
    (launch) => launch.addDiff(diff).addData(issue).addInstruction("Общее."),
  );
  const [first, second] = review.findings();
  const [thread] = review.threads();
  await review.run(skeptic, (launch) =>
    launch.addDiff(diff.only("**/*_test.go")).addDiff(diff.comments()).addFindings([second]));

  const lines = (side) => side.map(({ number, text }) => ({ number, text }));
  review.comment(JSON.stringify({
    has: review.has(issue),
    files: diff.files.map(({ path, oldPath, status, addedLines, removedLines }) =>
      ({ path, oldPath, status, addedLines: lines(addedLines), removedLines: lines(removedLines) })),
    changedLines: diff.changedLines,
    repeatedShare: diff.repeatedShare,
    touches: [diff.touches("**/*_test.go"), diff.touches("docs/**")],
    failed: [logicResult.failed, testsResult.failed],
    last: logicResult.last(verdict),
    all: logicResult.all("review assess"),
    first: { id: first.id, severity: first.severity, refuted: first.refuted, verdicted: first.verdicted },
    second: { id: second.id, duplicateOf: second.duplicateOf },
    thread: { id: thread.id, ours: thread.ours, resolved: thread.resolved, settled: thread.settled },
  }));
  review.closeThreads([thread]);
  review.addGap("миграции");
  review.publish([first]);
  review.comment("после");
};
