const { Stage } = require("llamer");

new Stage("logic").addInstruction("Review the change.").setOptional();

exports.review = async (review) => {
  review.publish([]);
};
