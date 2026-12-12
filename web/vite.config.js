import { defineConfig } from "vite";
export default defineConfig({
  build: {
    outDir: "../internal/webui/assets",
    emptyOutDir: true,
    rolldownOptions: {
      // antd's ES modules start with "use client", a React Server Components
      // marker that means nothing in this browser-only app. Rolldown warns once
      // per such module and Vite does not filter it. web/src has no directives
      // of its own, so the check has nothing else to report.
      checks: { moduleLevelDirective: false },
    },
  },
});
