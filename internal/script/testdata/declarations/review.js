const { Stage, Command, Data, file, skill, choice, integer, text } = require("llamer");

const verdict = new Command("assess", "record the verdict")
  .addOption("risk", choice("low", "high"), "how risky")
  .addOption("level", integer(1, 5), "how deep")
  .addOption("reason", text(), "why");

new Data("issue", "The issue");

new Stage("bare");

new Stage("logic")
  .addInstruction("Отвечай по-русски.")
  .addInstruction(file("prompts/logic.md"))
  .addInstruction(file("prompts/absent.md"))
  .addInstruction(skill("reviewing"))
  .addSkill("backend")
  .allow("rg", "review finding")
  .requireCommand(verdict)
  .requireCommand("review summary")
  .useProjectInstructions()
  .setDriver("pool")
  .setLevel(2)
  .setTimeout("40m")
  .setOptional();

exports.review = async () => {};
