import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// base "./" keeps asset URLs relative so the Hub can serve the shell from any
// disk root and any /w/<route> deep-link path.
export default defineConfig({
  base: "./",
  plugins: [react()],
  build: { outDir: "dist", sourcemap: false, target: "es2020" },
  test: { environment: "node", include: ["tests/**/*.test.ts"] },
});
