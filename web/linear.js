'use strict';
const assert = require('node:assert/strict');

// The CPU time this thread takes over f, in ms: a loaded machine's wait
// for a core moves the wall clock and not this.
const usage = process.threadCpuUsage ? () => process.threadCpuUsage() : () => process.cpuUsage(); // whole process before node 23.9
const ms = () => { const u = usage(); return (u.user + u.system) / 1000; };
const spent = (f) => { const t = ms(); f(); return ms() - t; };

// linear answers run(n), and fails unless run's work grows with n: a run
// takes at most four times what sixteen runs of a sixteenth take
// together, where a quadratic one takes sixteen times, and 20ms more (the
// clock may move only at the scheduler's tick, 1 to 4ms). Nothing in the
// scans can be counted: much of their work is the engine's own string
// methods and expressions. A busy sibling core or a collection only ever
// adds to a run, so each time is the least of its runs, five at most, and
// a run over two seconds fails at once, so a quadratic scan isn't run
// again.
function linear(name, run, n = 300000) {
  let small = Infinity, large = Infinity, got;
  for (let i = 0; i < 5; i++) {
    small = Math.min(small, spent(() => { for (let j = 0; j < 16; j++) run(Math.ceil(n / 16)); }));
    large = Math.min(large, spent(() => { got = run(n); }));
    if (large > 2000) break;
    if (large <= 4 * small + 20) return got;
  }
  assert.fail(`${name}: ${large}ms of CPU for ${n}, ${small}ms for sixteen of a sixteenth`);
}

module.exports = { linear };
