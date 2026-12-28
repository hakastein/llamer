const { Stage, Data } = require("llamer");

const issue = new Data("issue", "The issue");
const logic = new Stage("logic");
const tests = new Stage("tests");

exports.review = async (review) => {
  await review.runAll([logic, tests.with((launch) => launch.addData(issue))]);
};
