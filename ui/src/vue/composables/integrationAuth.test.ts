import assert from "node:assert/strict";
import { test } from "node:test";
import { createIntegrationAuthChecker, isHandledAuthWarning } from "./integrationAuth";
import type { McpServer } from "../../services/api";

test("retry checks only known auth failures and clears only successful reconnects", async () => {
  const calls: string[] = [];
  let connected = false;
  const checker = createIntegrationAuthChecker({
    list: async () =>
      [
        { name: "failed", integration: "managed" },
        { name: "healthy", integration: "managed" },
        { name: "local" },
      ] as McpServer[],
    tools: async (name) => {
      calls.push(name);
      if (name === "failed" && !connected) throw new Error("needs authentication");
    },
  });
  await checker.start();
  await checker.start();
  assert.deepEqual(calls, ["failed", "healthy"]);
  assert.deepEqual(checker.failed.value, ["failed"]);
  connected = true;
  await checker.retry();
  assert.deepEqual(calls, ["failed", "healthy", "failed"]);
  assert.deepEqual(checker.failed.value, []);
});

test("only a visible actionable notice suppresses its own auth warning", () => {
  const auth = "failed: Failed to list tools: needs authentication";
  assert.equal(isHandledAuthWarning(auth, ["failed"], true), true);
  assert.equal(isHandledAuthWarning(auth, ["failed"], false), false);
  assert.equal(isHandledAuthWarning("other: needs authentication", ["failed"], true), false);
  assert.equal(isHandledAuthWarning("failed: timeout", ["failed"], true), false);
});
