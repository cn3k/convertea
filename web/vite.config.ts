import { writeFileSync } from "node:fs";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [
    react(),

    // vite empties dist/ on every build, which also deletes the .gitkeep that lets
    // the go side compile before the frontend is built. this puts it back
    {
      name: "keep-dist-placeholder",
      closeBundle() {
        writeFileSync("dist/.gitkeep", "");
      },
    },
  ],

  // `npm run dev` only. in production the go binary serves the built files itself
  server: {
    port: 5173,
    host: "127.0.0.1",

    // forwards /api/* to the go backend so the frontend can just fetch("/api/...").
    // changed PORT on the backend? change it here too
    proxy: {
      "/api": {
        target: "http://localhost:7070",
        changeOrigin: true,
      },
    },
  },

  build: {
    // the go side embeds this folder (see web/embed.go), so don't rename it
    outDir: "dist",
  },
});
