const { Stage } = require("llamer");

const logic = new Stage("logic").addInstruction("Review the change.").addSkill("own");

exports.review = async (review) => {
  await review.run(logic, (launch) => launch.addDiff(review.diff));
  review.publish(review.findings());
};
