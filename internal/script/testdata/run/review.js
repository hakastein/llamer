const { Stage, Data } = require("llamer");

const issue = new Data("issue", "The issue");
const logic = new Stage("logic");
const tests = new Stage("tests");
const skeptic = new Stage("skeptic");

exports.review = async (review) => {
  const { diff } = review;
  await review.runAll(
    [logic.with((launch) => launch.addDiff(diff).addThreads(review.threads()).setLevel(3).addInstruction("Своё.")), tests],
    (launch) => launch.addDiff(diff).addData(issue).addInstruction("Общее."),
  );
  const [first, second] = review.findings();
  await review.run(skeptic, (launch) => launch.addFindings([second]));

  review.comment("до");
  review.closeThreads(review.threads());
  review.addGap("миграции");
  review.publish([first]);
  review.comment("после");
};
