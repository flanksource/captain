// Run with `node --test query_env.test.ts` (driven by request_timeout_ginkgo_test.go): the
// environment the bridge starts Claude Code with when initialize names one.
import assert from "node:assert/strict";
import { test } from "node:test";
import { queryEnv } from "./query_env.ts";

test("no initialize env leaves the SDK to inherit the bridge's environment", () => {
  assert.equal(queryEnv(undefined, { PATH: "/bin" }), undefined);
  assert.equal(queryEnv({}, { PATH: "/bin" }), undefined);
});

test("initialize's env goes on top of the bridge's own, which the SDK doesn't merge", () => {
  assert.deepEqual(
    queryEnv({ API_TIMEOUT_MS: "45000" }, { PATH: "/bin", API_TIMEOUT_MS: "600000" }),
    { PATH: "/bin", API_TIMEOUT_MS: "45000" },
  );
});
