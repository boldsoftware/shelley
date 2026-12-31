import assert from "node:assert/strict";
import { test } from "node:test";
import { applyStatus } from "./favicon";

const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 205 193"><path d="M0 0h1"/></svg>`;

test("ghosts the favicon while working", () => {
  assert.equal(applyStatus(svg, "ready"), svg);
  assert.equal(applyStatus(svg, "working"), svg.replace('193">', '193" opacity="0.35">'));
});
