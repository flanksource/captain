// Checks that every path index.css hands Tailwind to scan exists wherever the webapp builds, so
// the classes clicky-ui's components use are generated after the webapp's own utilities.
import { existsSync, readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

const here = dirname(fileURLToPath(import.meta.url));
const css = readFileSync(resolve(here, "index.css"), "utf8");
const sources = Array.from(css.matchAll(/@source\s+"([^"]+)"/g), (match) => match[1]!);

describe("index.css", () => {
  it("scans clicky-ui's components", () => {
    expect(sources.some((source) => source.includes("@flanksource/clicky-ui"))).toBe(true);
  });

  // A source that doesn't exist is skipped silently: the webapp's own `.hidden`
  // then outranks clicky-ui's `@3xl/app-shell:flex`, and the shell's nav never shows.
  it.each(sources)("scans %s, which exists", (source) => {
    const root = source.split("*")[0]!;
    expect(existsSync(resolve(here, root))).toBe(true);
  });
});
