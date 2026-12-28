const { Stage, Command, Data, text } = require("llamer");

const verdict = new Command("assess", "record the verdict").addOption("reason", text(), "why");
const issue = new Data("issue", "The issue");
const notes = new Data("notes", "The notes");
const logic = new Stage("logic").allow(verdict);
const skeptic = new Stage("skeptic");

exports.review = async (review) => {
  const { diff } = review;
  const result = await review.run(logic);
  const [first, second] = review.findings();
  const [thread] = review.threads();
  await review.run(skeptic);

  const paths = (part) => part.files.map((file) => file.path);
  const lines = (side) => side.map(({ number, text }) => ({ number, text }));
  review.comment(JSON.stringify({
    has: [review.has(issue), review.has(notes)],
    files: diff.files.map(({ path, oldPath, status, addedLines, removedLines }) =>
      ({ path, oldPath, status, addedLines: lines(addedLines), removedLines: lines(removedLines) })),
    changedLines: diff.changedLines,
    repeatedShare: diff.repeatedShare,
    touches: [diff.touches("**/*_test.go"), diff.touches("docs/**")],
    only: paths(diff.only("**/*_test.go")),
    comments: paths(diff.comments()),
    failed: result.failed,
    last: result.last(verdict),
    all: result.all(verdict),
    first: { id: first.id, severity: first.severity, refuted: first.refuted, verdicted: first.verdicted },
    second: { id: second.id, duplicateOf: second.duplicateOf },
    thread: { id: thread.id, ours: thread.ours, resolved: thread.resolved, settled: thread.settled },
  }));
  review.publish([]);
};
