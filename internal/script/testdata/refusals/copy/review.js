const { Stage } = require("llamer");

const logic = new Stage("logic");

exports.review = async (review) => {
  await review.run(logic);
  const [finding] = review.findings();
  review.publish([{ ...finding }]);
};
