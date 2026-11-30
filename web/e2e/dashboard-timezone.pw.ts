import { expect, test } from "@playwright/test";

test.use({ locale: "en-US", timezoneId: "Asia/Tokyo" });

test("dashboard uses account time and keeps both repeated hours on the chart", async ({
	page,
}) => {
	const user = {
		id: 2,
		email: "user@example.test",
		timezone: "America/New_York",
	};
	const qps = ["04:30", "05:30", "06:30", "07:30"].map((time, i) => ({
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
	await page.goto("/");
	await expect(page.getByText("01:30:17", { exact: true })).toBeVisible();
	const early = page.locator("svg text").filter({ hasText: /01:30 AM GMT-4/ });
	const late = page.locator("svg text").filter({ hasText: /01:30 AM GMT-5/ });
	await expect(early).toBeVisible();
	await expect(late).toBeVisible();
	const x = (element: SVGElement | HTMLElement) =>
		element.getBoundingClientRect().left;
	expect(await late.evaluate(x)).toBeGreaterThan(await early.evaluate(x));
});
