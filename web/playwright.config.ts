import { defineConfig } from "@playwright/test";

const baseURL = "http://127.0.0.1:4381";

export default defineConfig({
	testDir: "./e2e",
	testMatch: "**/*.pw.ts",
	outputDir: "./node_modules/.cache/playwright",
	use: { baseURL, channel: process.env.PW_CHANNEL ?? "chromium" },
	webServer: {
		command: "bun run preview --host 127.0.0.1 --port 4381 --strictPort",
		url: baseURL,
	},
});
