import assert from "node:assert/strict";
import { api, ApiError } from "./api";
import { automaticModelRediscovery, retryModelLookup } from "./modelLookupRetry";

for (const status of [0, 500, 503, 599]) {
  let calls = 0;
  const result = await retryModelLookup(
    async () => {
      if (++calls === 1) throw new ApiError("transient", status);
      return "ok";
    },
    () => true,
  );
  assert.equal(result, "ok");
  assert.equal(calls, 2);
}

for (const err of [
  new ApiError("denied", 401),
  new ApiError("denied", 403),
  new ApiError("other", 429),
  new DOMException("aborted", "AbortError"),
  new Error("invalid response"),
]) {
  let calls = 0;
  await assert.rejects(
    retryModelLookup(
      async () => {
        calls++;
        throw err;
      },
      () => true,
    ),
    (actual) => actual === err,
  );
  assert.equal(calls, 1);
}

let calls = 0;
await assert.rejects(
  retryModelLookup(
    async () => {
      calls++;
      throw new ApiError("stale", 503);
    },
    () => false,
  ),
);
assert.equal(calls, 1);

calls = 0;
await assert.rejects(
  retryModelLookup(
    async () => {
      calls++;
      throw new ApiError("still unavailable", 503);
    },
    () => true,
  ),
);
assert.equal(calls, 2);

let finish!: (value: { models: []; incomplete: boolean }) => void;
let posts = 0;
api.getModelsWithDiscovery = async (refresh = false) => {
  assert.equal(refresh, true);
  posts++;
  return new Promise((resolve) => {
    finish = resolve;
  });
};
const first = automaticModelRediscovery();
assert.equal(automaticModelRediscovery(), first);
assert.equal(posts, 1);
finish({ models: [], incomplete: true });
await first;
assert.equal(automaticModelRediscovery(), undefined);
assert.equal(posts, 1);
