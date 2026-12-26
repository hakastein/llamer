"use strict";

const host = require("__llamer");
const { _wrapReview } = require("llamer");
const workflow = require("./review.js");

module.exports = async () => {
  const raw = await host.wait();
  if (!raw) return null;
  if (typeof workflow.review !== "function") {
    host.fail("exports.review не является функцией");
  }
  await workflow.review(_wrapReview(raw));
  return null;
};
