import type { Plugin } from "vite";
import { __APP_INFO__ } from "./utils";

/**
 * Emits `/version.json` into the production build output (and serves it during dev)
 * so the running frontend can detect seamless online updates without breaking active streams.
 */
export function viteVersionFilePlugin(): Plugin {
  const payload = JSON.stringify(
    {
      version: __APP_INFO__.pkg.version,
      git_commit: __APP_INFO__.gitCommit,
      build_time: __APP_INFO__.lastBuildTime
    },
    null,
    2
  );

  return {
    name: "vite:aegis-version-file",
    configureServer(server) {
      server.middlewares.use("/version.json", (_req, res) => {
        res.setHeader("Content-Type", "application/json; charset=utf-8");
        res.setHeader("Cache-Control", "no-store, no-cache, must-revalidate");
        res.end(payload);
      });
    },
    generateBundle() {
      this.emitFile({
        type: "asset",
        fileName: "version.json",
        source: payload + "\n"
      });
    }
  };
}
