import assert from "node:assert/strict";
import { test } from "node:test";
import { api } from "../../services/api";
import {
  bulkDismissal,
  dismissInput,
  forgetInputDismissal,
  pendingUndo,
  type InputRequest,
} from "./inputDismissals";

function request(id: string, sequence: number): InputRequest {
  return { conversation_id: id, wait_details: { input_sequence_id: sequence } };
}

test("answering one dismissed request leaves the rest of the batch undoable", async (t) => {
  t.mock.timers.enable({ apis: ["setInterval"] });
  const restored: string[] = [];
  t.mock.method(api, "dismissInput", async (id: string, _seq: number, undo: boolean) => {
    if (undo) restored.push(id);
  });
  dismissInput([request("answered", 1), request("waiting", 2)]);
  forgetInputDismissal("answered", 1);
  assert.equal(pendingUndo("answered"), undefined);
  const batch = bulkDismissal.value;
  assert.ok(batch);
  assert.equal(pendingUndo("waiting"), batch);
  await batch.undo();
  assert.deepEqual(restored, ["waiting"]);
});

test("a send cannot clear a newer request's undo, and an empty batch stops offering undo", (t) => {
  t.mock.timers.enable({ apis: ["setInterval"] });
  t.mock.method(api, "dismissInput", async () => {});
  dismissInput([request("chat", 4)]);
  forgetInputDismissal("chat", 3);
  assert.ok(pendingUndo("chat", 4));
  assert.ok(bulkDismissal.value);

  forgetInputDismissal("chat", 4);
  assert.equal(pendingUndo("chat"), undefined);
  assert.equal(bulkDismissal.value, undefined);
});
