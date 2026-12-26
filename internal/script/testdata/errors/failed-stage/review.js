const { Stage } = require("llamer");

const logic = new Stage("logic").allow("review summary");

exports.review = async (review) => {
  const result = await review.run(logic);
  result.last("review summary");
};
