import { expect, test } from "@playwright/test";

test.use({ locale: "en-US", timezoneId: "Asia/Tokyo" });

test.beforeEach(async ({ page }) => {
	const user = {
		id: 2,
		email: "user@example.test",
		timezone: "America/New_York",
	};
	const qps = ["05:30", "05:50", "06:10", "06:30"].map((time, i) => ({
		timestamp: `2026-11-01T${time}:00Z`,
		count: i + 1,
	}));
	await page.addInitScript(
		(u) => localStorage.setItem("user", JSON.stringify(u)),
		user,
	);
	await page.route("**/api/**", (route) => {
		const path = new URL(route.request().url()).pathname;
		if (path.endsWith("/auth/refresh"))
			return route.fulfill({ json: { user } });
		if (path.endsWith("/stats/queries"))
			return route.fulfill({
				json: {
					total: qps,
					blocked: [],
					qps,
					blockedQps: [],
					domains: [],
					activity: [],
				},
			});
		if (path.endsWith("/logs"))
			return route.fulfill({
				json: {
					total: 1,
					items: [
						{
							timestamp: Date.parse("2026-11-01T06:30:17Z") / 1000,
							domain: "example.test",
							deviceName: "Laptop",
							blocked: false,
						},
					],
				},
			});
		return route.fulfill({ json: [] });
	});
});

for (const width of [375, 768]) {
	test(`QPS ticks fit at ${width}px and distinguish repeated account hours`, async ({
		page,
	}) => {
		await page.setViewportSize({ width, height: 900 });
		await page.goto("/");
		await expect(page.getByText("01:30:17", { exact: true })).toBeVisible();
		const labels = page.locator("svg text").filter({ hasText: /GMT/ });
		for (const [range, prefix] of [
			["24h", ""],
			["7d", "Sun, "],
		] as const) {
			await page.getByRole("combobox", { name: "Range" }).selectOption(range);
			await expect(labels.first()).toHaveText(`${prefix}01:30 AM GMT-4`);
			await expect(labels.last()).toHaveText(`${prefix}01:30 AM GMT-5`);
			if (width === 768 && range === "24h") await expect(labels).toHaveCount(4);
			await page.evaluate(() => document.fonts.ready);
			const bounds = await labels.evaluateAll((elements) => {
				const svg = elements[0]?.closest("svg")?.getBoundingClientRect();
				if (!svg) throw new Error("Missing QPS chart");
				return {
					width: svg.width,
					labels: elements.map((element) => {
						const r = element.getBoundingClientRect();
						return { left: r.left - svg.left, right: r.right - svg.left };
					}),
				};
			});
			let minimumLeft = 0;
			for (const label of bounds.labels) {
				expect(
					label.left,
					`${range}: clipped or overlapping tick`,
				).toBeGreaterThanOrEqual(minimumLeft);
				expect(label.right, `${range}: right edge clipped`).toBeLessThanOrEqual(
					bounds.width,
				);
				minimumLeft = label.right + 4;
			}
		}
	});
}
