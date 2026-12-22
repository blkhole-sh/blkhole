import { defineConfig } from "@playwright/test";

const baseURL = "http://localhost:4381";

export default defineConfig({
	testDir: "./e2e",
	testMatch: "**/*.pw.ts",
	outputDir: "./node_modules/.cache/playwright",
	use: { baseURL, channel: process.env.PW_CHANNEL ?? "chromium" },
	webServer: {
		command: "bun run preview --host localhost --port 4381 --strictPort",
		url: baseURL,
	},
});
