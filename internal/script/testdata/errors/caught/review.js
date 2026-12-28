const { Stage } = require("llamer");

const logic = new Stage("logic");

exports.review = async (review) => {
  try {
    await review.run(logic);
  } catch {
    review.publish([]);
  }
};
