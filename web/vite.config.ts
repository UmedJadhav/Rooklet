import { defineConfig } from "vite";
export default defineConfig({
  base: "/console/",
  build: {
    outDir: "../internal/control/console",
    emptyOutDir: true,
    assetsDir: ".",
    rollupOptions: {
      output: { entryFileNames: "app.js", assetFileNames: "[name][extname]" },
    },
  },
  server: { host: "127.0.0.1" },
});
