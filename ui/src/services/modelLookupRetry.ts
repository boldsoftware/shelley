import { api, ApiError } from "./api";

let rediscoveryStarted = false;
let rediscoveryInFlight: ReturnType<typeof api.getModelsWithDiscovery> | undefined;

// One automatic POST per page; a remounted chat may join the in-flight request.
export function automaticModelRediscovery() {
  if (!rediscoveryStarted) {
    rediscoveryStarted = true;
    rediscoveryInFlight = api.getModelsWithDiscovery(true).finally(() => {
      rediscoveryInFlight = undefined;
    });
  }
  return rediscoveryInFlight;
}

// Only use for idempotent metadata GETs, never prompts or rediscovery POSTs.
export async function retryModelLookup<T>(
  lookup: () => Promise<T>,
  isCurrent: () => boolean,
): Promise<T> {
  try {
    return await lookup();
  } catch (err) {
    if (
      isCurrent() &&
      err instanceof ApiError &&
      (err.status === 0 || (err.status >= 500 && err.status < 600))
    ) {
      return lookup();
    }
    throw err;
  }
}
