import { test, expect } from "bun:test";

import { downloadHref } from "./file-download.js";
test("downloadHref asks the server for an attachment, keeping an existing query", () => {
  expect(downloadHref("/api/sessions/s/files/f")).toBe("/api/sessions/s/files/f?download=1");
  expect(downloadHref("/api/sessions/s/files/f?v=3")).toBe("/api/sessions/s/files/f?v=3&download=1");
});
