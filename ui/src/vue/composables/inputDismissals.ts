import { ref, shallowReactive, shallowRef } from "vue";
import { api } from "../../services/api";
import type { ConversationWithState } from "../../types";

// The drawer and the reply share one undo window, even across navigation.
export type InputRequest = Pick<ConversationWithState, "conversation_id" | "wait_details">;
type Batch = { saving: boolean; undo: () => Promise<void> };
type Pending = { row: InputRequest; batch: Batch; forget: (id: string) => void };
const pending = shallowReactive(new Map<string, Pending>());
export const bulkDismissal = shallowRef<Batch>();
export const dismissalError = ref("");

export function pendingUndo(id: string, sequence?: number) {
  const entry = pending.get(id);
  if (entry && (!sequence || entry.row.wait_details.input_sequence_id === sequence))
    return entry.batch;
}

export function pendingRequest(id: string) {
  return pending.get(id)?.row;
}

export function pendingDismissal(row: InputRequest) {
  return pendingUndo(row.conversation_id, row.wait_details?.input_sequence_id);
}

export function forgetInputDismissal(id: string, sequence: number) {
  const entry = pending.get(id);
  if (entry?.row.wait_details.input_sequence_id === sequence) entry.forget(id);
}

export function dismissInput(request: InputRequest | InputRequest[]) {
  const rows = Array.isArray(request) ? request : [request];
  const targets = new Map<string, number>();
  for (const row of rows) {
    const seq = row.wait_details.input_sequence_id;
    if (seq && !pendingDismissal(row)) targets.set(row.conversation_id, seq);
  }
  if (!targets.size) return;
  dismissalError.value = "";
  function remove(id: string) {
    if (pending.get(id)?.batch === batch) pending.delete(id);
    targets.delete(id);
  }
  function clear() {
    clearInterval(timer);
    if (bulkDismissal.value === batch) bulkDismissal.value = undefined;
    for (const id of targets.keys()) remove(id);
  }
  function forget(id: string) {
    remove(id);
    if (!targets.size) clear();
  }
  async function save(undo: boolean) {
    const ids = [...targets.keys()];
    const results = await Promise.allSettled(
      ids.map((id) => api.dismissInput(id, targets.get(id)!, undo)),
    );
    const failed = ids.filter((id, i) => targets.has(id) && results[i].status === "rejected");
    for (const id of failed) remove(id);
    if (failed.length)
      dismissalError.value = `Could not ${undo ? "restore" : "dismiss"} ${failed.length === 1 ? "request" : `${failed.length} requests`}.`;
    if (!targets.size) clear();
  }
  async function undo() {
    clearInterval(timer);
    batch.saving = true;
    await saved;
    await save(true);
    clear();
  }
  const batch = shallowReactive({ saving: false, undo });
  if (Array.isArray(request)) bulkDismissal.value = batch;
  for (const row of rows) {
    if (targets.has(row.conversation_id)) pending.set(row.conversation_id, { row, batch, forget });
  }

  // Save now, even if the tab closes. Only the offer to undo expires.
  const saved = save(false);
  let remaining = 7000;
  const timer = setInterval(() => {
    if (document.hidden || document.querySelector(".undo-request:is(:hover, :focus-visible)"))
      return;
    remaining -= 250;
    if (remaining <= 0) clear();
  }, 250);
}
