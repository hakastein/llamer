const { Stage } = require("llamer");

const tests = new Stage("tests").allow("review summary");

exports.review = async (review) => {
  const result = await review.run(tests);
  result.last("review summary");
};
