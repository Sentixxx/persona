import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// base "/" makes asset URLs absolute (/assets/...), so a direct visit to a deep link such as
// /w/pools or /w/tree/node-1 loads them from the Hub root instead of /w/assets/... (HTML fallback).
export default defineConfig({
  base: "/",
  plugins: [react()],
  build: { outDir: "dist", sourcemap: false, target: "es2020" },
  test: { environment: "node", include: ["tests/**/*.test.ts"] },
});
