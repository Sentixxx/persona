import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// Standalone build config for previewing the plugin-assembled Assistant & Session Tree page
// without touching Persona Core's main production bundle or first-screen budget.
export default defineConfig({
  plugins: [react()],
  base: "./",
  build: {
    outDir: "dist-session-tree",
    emptyOutDir: true,
    rollupOptions: {
      input: "session-tree.html",
    },
  },
});
