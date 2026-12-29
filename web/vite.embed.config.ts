import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import path from "path";

// Separate ES module entry for <mtix-decisions-v1> (ADR-008 section 9.3, MTIX-219.20).
// The output is one self-contained file with no CSS file: styles live in the shadow root.
export default defineConfig({
  plugins: [react()],
  resolve: { alias: { "@": path.resolve(__dirname, "./src") } },
  define: { "process.env.NODE_ENV": JSON.stringify("production") },
  publicDir: false,
  build: {
    outDir: "dist-embed",
    emptyOutDir: true,
    sourcemap: false,
    lib: { entry: path.resolve(__dirname, "src/embed/decisions.ts"), formats: ["es"], fileName: () => "decisions.js" },
    rollupOptions: { output: { inlineDynamicImports: true } },
  },
});
