import assert from "node:assert/strict";
import { test } from "node:test";
import { titleSlug } from "./conversationTitle";

test("titleSlug turns a typed title back into a slug", () => {
  assert.equal(titleSlug("Fix header alignment"), "fix-header-alignment");
  assert.equal(titleSlug("Fix ui in cp 2"), "fix-ui-in-cp-2");
  assert.equal(titleSlug("  Ünïcode_and  spaces!! "), "ncode-and-spaces");
  assert.equal(titleSlug("!!!"), "");
  assert.equal(titleSlug("a".repeat(59) + " b"), "a".repeat(59));
});
