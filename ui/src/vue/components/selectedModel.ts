// Shared "which model do we start with" logic. Both the composer and the
// customized-build rebase action need a *ready* model id, seeded from the
// user's last pick, and both must agree on where that pick is stored.
import type { Model } from "../../types";
import { canSendWithModel } from "../../utils/modelSetupHint";

export const SELECTED_MODEL_KEY = "shelley_selected_model";

export function storedSelectedModel(): string | undefined {
  return localStorage.getItem(SELECTED_MODEL_KEY) || undefined;
}

/** The model the server uses when none is named, as a profile's "" model. */
export function serverDefaultModel(): string {
  return window.__SHELLEY_INIT__?.default_model || "";
}

// currentModelId maps a former model ID, which a conversation or the stored
// pick may hold from before its integration's naming changed, to the ID the
// server lists the model under now. Other IDs come back unchanged.
export function currentModelId(models: Pick<Model, "id" | "aliases">[], id: string): string {
  if (models.some((m) => m.id === id)) return id;
  return models.find((m) => m.aliases?.includes(id))?.id ?? id;
}

// pickReadyModel resolves the model to start with: the caller's preference if
// it is ready, else the server's default if that is ready, else any ready
// model. "" when the catalog serves nothing ready — deliberately no invented
// fallback id, which would turn "no models configured" into a confusing
// "Unsupported model" from the server.
export function pickReadyModel(
  models: Pick<Model, "id" | "ready" | "aliases">[],
  preferred?: string,
  providerIds?: readonly string[],
): string {
  if (preferred) preferred = currentModelId(models, preferred);
  const ready = (id?: string) => !!id && models.some((m) => m.id === id && m.ready);
  if (preferred?.startsWith("provider:")) {
    if (providerIds === undefined) return ready(preferred) ? preferred : "";
    return canSendWithModel(preferred, undefined, providerIds) ? preferred : "";
  }
  // A ChatGPT account's model is never swapped for one billed elsewhere.
  if (preferred?.startsWith("chatgpt:")) return ready(preferred) ? preferred : "";
  if (ready(preferred)) return preferred as string;
  if (ready(serverDefaultModel())) return serverDefaultModel();
  return models.find((m) => m.ready)?.id || "";
}

// An incomplete catalog cannot prove a saved pick is gone, but it can still
// supply a ready model to a new user or resolve a saved alias.
export function pickInitialModel(
  models: Pick<Model, "id" | "ready" | "aliases">[],
  preferred: string | undefined,
  incomplete: boolean,
): string {
  const ready = pickReadyModel(models, preferred);
  if (
    preferred &&
    (preferred.startsWith("provider:") ||
      (incomplete && ready !== currentModelId(models, preferred)))
  )
    return preferred;
  return ready;
}
