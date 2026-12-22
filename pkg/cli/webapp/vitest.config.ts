import path from "node:path";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";
import { clickySource } from "./vite.config";

// CAPTAIN_UI_CLICKY_SOURCE=1 resolves @flanksource/clicky-ui from the sibling
// checkout, the way the dev server does, so tests can exercise exports that
// are not in the published package yet.
const useClickySource = process.env.CAPTAIN_UI_CLICKY_SOURCE === "1";

// Packages in pnpm's shared store or the sibling checkout sit outside this
// webapp's node_modules. Node would load them natively, with another React or,
// for a package that does not declare it (country-flag-icons), none at all. They
// are inlined through Vite, where `resolve.dedupe` pins React as in the app.
const ownModules = path.resolve(__dirname, "node_modules");
const foreignModules = new RegExp(
  `^(?!${ownModules.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}).*/node_modules/`,
);

export default defineConfig({
  plugins: [useClickySource && (await clickySource()), react()],
  resolve: {
    dedupe: ["react", "react-dom", "@tanstack/react-query", "monaco-editor"],
  },
  test: {
    environment: "jsdom",
    setupFiles: ["./src/test-setup.ts"],
    server: {
      deps: {
        inline: [foreignModules, /@testing-library\/jest-dom/],
      },
    },
  },
});
