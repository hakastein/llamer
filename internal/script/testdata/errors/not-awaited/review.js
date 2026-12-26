const { Stage } = require("llamer");

const logic = new Stage("logic");

exports.review = async (review) => {
  review.run(logic);
};
