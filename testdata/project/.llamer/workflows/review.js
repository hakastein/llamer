const { Stage, Data } = require("llamer");

const issue = new Data("issue", "The task the code was written for");
const logic = new Stage("logic").addInstruction("Review the change.");

exports.review = async (review) => {
  await review.run(logic, (launch) => {
    launch.addDiff(review.diff);
    if (review.has(issue)) launch.addData(issue);
  });
  review.publish(review.findings());
};
