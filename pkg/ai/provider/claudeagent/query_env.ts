// The environment the bridge starts Claude Code with: its own, with initialize's env on top.
// Kept free of runtime imports so `node --test query_env.test.ts` exercises it without the SDK.

type Env = Record<string, string | undefined>;

// queryEnv is options.env for a query whose initialize named env, undefined
// otherwise so the SDK inherits the bridge's environment. The SDK doesn't merge
// options.env with process.env, so a variable captain adds, such as
// API_TIMEOUT_MS, must carry the bridge's own environment with it.
export function queryEnv(
  extra: Record<string, string> | undefined,
  base: Env,
): Env | undefined {
  if (!extra || Object.keys(extra).length === 0) {
    return undefined;
  }
  return { ...base, ...extra };
}
