import { test, expect } from "bun:test";
import { readFileSync } from "node:fs";

const jsx = readFileSync(new URL("./GlobalSettings.jsx", import.meta.url), "utf8");

test("GlobalSettings gates all settings-fetch hooks on open so closed sheets make 0 startup requests", () => {
  for (const name of [
    "useCompactAt",
    "useCompactStrategy",
    "useCompactModel",
    "useSubagentModels",
    "useDreamingModels",
    "useKeepAlive",
    "useDevices",
    "useSavedSecrets",
    "useVoiceSettings",
  ]) {
    expect(jsx).toContain(`${name}(open)`);
  }
  // Subagent & voice settings share the app-wide model catalog instead of private /api/models fetches.
  expect(jsx).not.toContain('api("GET", "/api/models")');
  expect(jsx).toContain("loadModelCatalog()");
});
