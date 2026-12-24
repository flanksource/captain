import path from "node:path";
import { pathToFileURL } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type PluginOption } from "vite";
import { browserDefines } from "./viteBrowserDefines";

const apiTarget = process.env.CAPTAIN_API_URL || "http://localhost:8080";
const clickyCheckout = path.resolve(__dirname, "../../../../clicky-ui/packages/ui");

// Runs @flanksource/clicky-ui from the sibling checkout's source. The plugin comes from that checkout
// too, so it always knows the entries the source has.
export async function clickySource(): Promise<PluginOption> {
  const plugin = pathToFileURL(path.join(clickyCheckout, "scripts/clicky-dev.ts")).href;
  const { clickyDev } = await import(/* @vite-ignore */ plugin);
  return clickyDev({ checkout: clickyCheckout });
}

export default defineConfig(async ({ command }) => {
  const useClickySource =
    process.env.CAPTAIN_UI_CLICKY_SOURCE === "1" ||
    (command === "serve" && process.env.CAPTAIN_UI_CLICKY_SOURCE !== "0");

  return {
    base: "/",
    define: browserDefines(command),
    plugins: [useClickySource && (await clickySource()), tailwindcss(), react()],
    resolve: {
      alias: [
        { find: "@", replacement: path.resolve(__dirname, "./src") },
      ],
      dedupe: [
        "react",
        "react-dom",
        "@tanstack/react-query",
        "monaco-editor",
      ],
    },
    server: {
      proxy: {
        "/api": apiTarget,
        "/health": apiTarget,
        // The git smart-HTTP transport. Without this, `captain serve --dev`
        // answers a push with the dev server's index.html and the client
        // reports a protocol error rather than a missing route.
        "/git": apiTarget,
      },
    },
    build: {
      outDir: "dist/app",
      emptyOutDir: true,
    },
  };
});
