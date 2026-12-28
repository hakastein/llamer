"use strict";

const host = require("__llamer");

const unwrap = (v) => (v === undefined ? null : v);

class Command {
  constructor(name, description = "") {
    this._handle = host.command(unwrap(name), unwrap(description));
  }
  addOption(name, spec, hint = "") {
    host.addOption(this._handle, unwrap(name), unwrap(spec), unwrap(hint));
    return this;
  }
}

class Data {
  constructor(name, description = "") {
    this._handle = host.data(unwrap(name), unwrap(description));
  }
}

class BoundStage {
  constructor(stage, configure) {
    this.stage = stage;
    this.configure = configure;
  }
}

class Stage {
  constructor(name) {
    this._handle = host.stage(unwrap(name));
  }
  addInstruction(instruction) {
    host.addInstruction(this._handle, unwrap(instruction));
    return this;
  }
  addSkill(name) {
    host.addSkill(this._handle, unwrap(name));
    return this;
  }
  allow(...items) {
    host.allow(this._handle, items.map((x) => (x instanceof Command ? x._handle : unwrap(x))));
    return this;
  }
  requireCommand(cmd) {
    host.requireCommand(this._handle, cmd instanceof Command ? cmd._handle : unwrap(cmd));
    return this;
  }
  useProjectInstructions() {
    host.useProjectInstructions(this._handle);
    return this;
  }
  setDriver(route) {
    host.setDriver(this._handle, unwrap(route));
    return this;
  }
  setLevel(level) {
    host.setLevel(this._handle, unwrap(level));
    return this;
  }
  setTimeout(duration) {
    host.setTimeout(this._handle, unwrap(duration));
    return this;
  }
  setOptional() {
    host.setOptional(this._handle);
    return this;
  }
  with(configure) {
    if (typeof configure !== "function") host.fail("with принимает функцию");
    return new BoundStage(this, configure);
  }
}

class Launch {
  constructor(handle) {
    this._handle = handle;
  }
  addDiff(diff) {
    host.launchAddDiff(this._handle, unwrap(diff));
    return this;
  }
  addThreads(threads) {
    host.launchAddThreads(this._handle, unwrap(threads));
    return this;
  }
  addFindings(findings) {
    host.launchAddFindings(this._handle, unwrap(findings));
    return this;
  }
  addData(data) {
    host.launchAddData(this._handle, data instanceof Data ? data._handle : unwrap(data));
    return this;
  }
  addInstruction(text) {
    host.launchAddInstruction(this._handle, unwrap(text));
    return this;
  }
  setLevel(level) {
    host.launchSetLevel(this._handle, unwrap(level));
    return this;
  }
}

function wrapReview(raw) {
  const buildLaunch = (entry, common) => {
    let stage, own;
    if (entry instanceof BoundStage) {
      stage = entry.stage;
      own = entry.configure;
    } else if (entry instanceof Stage) {
      stage = entry;
    } else {
      host.fail("ожидается Stage");
    }
    const launch = new Launch(host.newLaunch(stage._handle));
    if (common !== undefined) {
      if (typeof common !== "function") host.fail("настройка запуска должна быть функцией");
      common(launch);
    }
    if (own !== undefined) own(launch);
    return launch._handle;
  };
  const unwrapCmd = (cmd) => (cmd instanceof Command ? cmd._handle : unwrap(cmd));
  const wrapResult = (res) => ({
    get failed() { return res.failed; },
    all(cmd) { return res.all(unwrapCmd(cmd)); },
    last(cmd) { return res.last(unwrapCmd(cmd)); },
  });
  return {
    get diff() { return raw.diff; },
    threads() { return raw.threads(); },
    findings() { return raw.findings(); },
    has(data) { return raw.has(data instanceof Data ? data._handle : unwrap(data)); },
    async run(entry, configure) {
      const results = await this.runAll([entry], configure);
      return results[0];
    },
    async runAll(entries, configure) {
      if (!Array.isArray(entries)) host.fail("runAll принимает список этапов");
      const launches = entries.map((e) => buildLaunch(e, configure));
      const results = await raw.runAll(launches);
      return results.map(wrapResult);
    },
    comment(text) { raw.comment(unwrap(text)); },
    addGap(text) { raw.addGap(unwrap(text)); },
    closeThreads(threads) { raw.closeThreads(unwrap(threads)); },
    publish(findings) { raw.publish(unwrap(findings)); },
  };
}

module.exports = {
  Stage,
  Command,
  Data,
  file: (path) => host.file(unwrap(path)),
  skill: (name) => host.skill(unwrap(name)),
  choice: (...values) => host.choice(values.map(unwrap)),
  integer: (min, max) => host.integer(unwrap(min), unwrap(max)),
  text: () => host.text(),
  _wrapReview: wrapReview,
};
